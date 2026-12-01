package compute

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/pennsieve/account-service/internal/clients"
	"github.com/pennsieve/account-service/internal/store_dynamodb"
	"github.com/pennsieve/account-service/internal/utils"
	"github.com/pennsieve/account-service/policies"
)

// rolePolicyDocument is the scoped IAM permission policy of a user's compute
// role: served to agents (GET /role-policy) and rendered into the
// CloudFormation template, both from policies/compute-role-policy.json, so the
// two can't drift. Change that file to change the policy for all future roles.
//
// The policy uses permissions boundaries to prevent privilege escalation:
// - Statement 1: Allow service actions (no IAM mutation, plus iam:CreateServiceLinkedRole)
// - Statement 2: Allow IAM role/policy management for Terraform
// - Statement 3: Allow read-only CloudWatch metric reads (no writes, no alarms, no logs)
// - Statement 4: Deny CreateRole without permissions boundary attached
// - Statement 5: Deny removing permissions boundaries from roles
// - Statement 6: Deny modifying the cross-account role itself (Pennsieve-Compute-* and legacy ROLE-*)
//
// AllowMetricReads deliberately carries no Condition. A
// `cloudwatch:namespace` condition reads like tighter scoping, but that key
// is only evaluated for publish actions (PutMetricData) — on ListMetrics,
// GetMetricData and GetMetricStatistics it is never satisfied, so adding it
// denies every read instead of narrowing it. Verified empirically: the same
// policy with the condition returns AccessDenied for AWS/S3, without it
// returns the data. CloudWatch metric reads support no resource-level
// scoping either, hence Resource "*".
var rolePolicyDocument = policies.ComputeRolePolicy

// RolePolicyJSON returns the raw role policy document for testing.
func RolePolicyJSON() string {
	return rolePolicyDocument
}

// roleConfigResponse is the JSON envelope returned by the role-policy endpoint.
type roleConfigResponse struct {
	RoleName            string          `json:"roleName"`
	PolicyDocument      json.RawMessage `json:"policyDocument"`
	TrustPolicyDocument json.RawMessage `json:"trustPolicyDocument"`
	// ExternalId is the sts:ExternalId the trust policy requires; the account
	// is registered with it.
	ExternalId string `json:"externalId,omitempty"`
	// PennsieveAccountId is the account the role trusts: the template's
	// PennsieveAccountId parameter.
	PennsieveAccountId string `json:"pennsieveAccountId,omitempty"`
	// AccountId is the AWS account being connected (?accountId=), the
	// template's AccountId parameter: the stack is created only there. Without
	// it, the console asks for it.
	AccountId string `json:"accountId,omitempty"`
	// CloudFormation is how to create the role from the published template,
	// with an external ID and when a template is published.
	CloudFormation *cloudFormationSetup `json:"cloudFormation,omitempty"`
}

// cloudFormationSetup is the compute role's template and two ways to create
// a stack from it with this role setup's parameters: the AWS console's
// quick-create page, or a command for AWS CloudShell (or any aws CLI).
type cloudFormationSetup struct {
	TemplateUrl       string `json:"templateUrl"`
	TemplateVersion   string `json:"templateVersion"`
	QuickCreateUrl    string `json:"quickCreateUrl"`
	CloudShellCommand string `json:"cloudShellCommand"`
}

// newCloudFormationSetup is the template at templateURL (version) with
// resp's parameters; nil without a template URL or an external ID. The stack
// is named after the role, in region.
func newCloudFormationSetup(templateURL, version, region string, resp roleConfigResponse) *cloudFormationSetup {
	if templateURL == "" || resp.ExternalId == "" {
		return nil
	}
	params := url.Values{}
	params.Set("templateURL", templateURL)
	params.Set("stackName", resp.RoleName)
	params.Set("param_RoleName", resp.RoleName)
	params.Set("param_ExternalId", resp.ExternalId)
	params.Set("param_PennsieveAccountId", resp.PennsieveAccountId)
	params.Set("param_AccountId", resp.AccountId)
	quickCreate := fmt.Sprintf("https://console.aws.amazon.com/cloudformation/home?region=%s#/stacks/quickcreate?%s",
		url.QueryEscape(region), quickCreateQuery(params))
	command := strings.Join([]string{
		"aws cloudformation create-stack",
		"--region " + region,
		"--stack-name " + resp.RoleName,
		"--template-url '" + templateURL + "'",
		"--parameters",
		"ParameterKey=RoleName,ParameterValue=" + resp.RoleName,
		"ParameterKey=ExternalId,ParameterValue=" + resp.ExternalId,
		"ParameterKey=PennsieveAccountId,ParameterValue=" + resp.PennsieveAccountId,
		"ParameterKey=AccountId,ParameterValue=" + accountIdOrPlaceholder(resp.AccountId),
		"--capabilities CAPABILITY_NAMED_IAM",
	}, " ")
	return &cloudFormationSetup{
		TemplateUrl:       templateURL,
		TemplateVersion:   version,
		QuickCreateUrl:    quickCreate,
		CloudShellCommand: command,
	}
}

// templateURLLifetime is how long a presigned template link works: long
// enough to open the console and create the stack. A link signed with the
// Lambda's temporary credentials stops working when they expire, which can be
// sooner; the app asks for a new setup each time.
const templateURLLifetime = time.Hour

type templatePresigner interface {
	PresignGetObject(ctx context.Context, params *s3.GetObjectInput, optFns ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error)
}

// cfnTemplateURL is the compute role template's link: CFN_TEMPLATE_URL, or,
// with CFN_TEMPLATE_BUCKET and CFN_TEMPLATE_KEY set, a link presigned for
// that object. The bucket is public-read where it can be; where account-wide
// S3 Block Public Access forbids that (clin), it is private and
// CloudFormation reads the template through the signed link instead.
func cfnTemplateURL(ctx context.Context, presigner templatePresigner) (string, error) {
	bucket, key := os.Getenv("CFN_TEMPLATE_BUCKET"), os.Getenv("CFN_TEMPLATE_KEY")
	if bucket == "" || key == "" {
		return os.Getenv("CFN_TEMPLATE_URL"), nil
	}
	req, err := presigner.PresignGetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucket),
		Key:    aws.String(key),
	}, s3.WithPresignExpires(templateURLLifetime))
	if err != nil {
		return "", fmt.Errorf("presigning s3://%s/%s: %w", bucket, key, err)
	}
	return req.URL, nil
}

// accountIdOrPlaceholder is accountId, or, not knowing it, a placeholder the
// user replaces in the command (CloudFormation refuses it as it stands).
func accountIdOrPlaceholder(accountId string) string {
	if accountId == "" {
		return "<your-aws-account-id>"
	}
	return accountId
}

// quickCreateQuery is params in the console's order (templateURL, stackName,
// then the parameters), query-encoded; a parameter without a value is left
// out, for the console to ask.
func quickCreateQuery(params url.Values) string {
	order := []string{"templateURL", "stackName", "param_RoleName", "param_ExternalId", "param_PennsieveAccountId", "param_AccountId"}
	parts := make([]string, 0, len(order))
	for _, k := range order {
		if params.Get(k) == "" {
			continue
		}
		parts = append(parts, k+"="+url.QueryEscape(params.Get(k)))
	}
	return strings.Join(parts, "&")
}

// awsAccountIdPattern is an AWS account ID.
var awsAccountIdPattern = regexp.MustCompile(`^[0-9]{12}$`)

// buildRoleConfig is the role configuration for a new role trusting
// pennsieveAccountId, with a freshly issued external ID.
func buildRoleConfig(roleName, pennsieveAccountId string, newExternalId func() (string, error)) (roleConfigResponse, error) {
	externalId, err := newExternalId()
	if err != nil {
		return roleConfigResponse{}, err
	}
	trust, err := clients.TrustPolicy(pennsieveAccountId, externalId)
	if err != nil {
		return roleConfigResponse{}, err
	}
	return roleConfigResponse{
		RoleName:            roleName,
		PolicyDocument:      json.RawMessage(rolePolicyDocument),
		TrustPolicyDocument: json.RawMessage(trust),
		ExternalId:          externalId,
		PennsieveAccountId:  pennsieveAccountId,
	}, nil
}

// legacyRoleSetupGone answers a role setup asked for without an external ID:
// the agent's registration with an unconditional trust policy is retired.
const legacyRoleSetupGone = `{"message":"A role without an external ID is no longer supported. Connect the account in the Pennsieve web app: Analysis → Compute Nodes → Connect AWS account."}`

// issueRoleCode records the external ID in resp as issued to userId, for
// resp's role, until ExternalIdLifetime from now.
func issueRoleCode(ctx context.Context, codes store_dynamodb.RoleCodeStore, resp roleConfigResponse, userId string, now time.Time) error {
	return codes.Issue(ctx, store_dynamodb.RoleCode{
		ExternalId: resp.ExternalId,
		UserId:     userId,
		RoleName:   resp.RoleName,
		IssuedAt:   now.Unix(),
		ExpiresAt:  now.Add(clients.ExternalIdLifetime).Unix(),
	})
}

// GetRolePolicyHandler returns a role setup for connecting an AWS account: the
// role's name, permission and trust policies, the external ID issued for it,
// and how to create it from the CloudFormation template.
// GET /role-policy?externalId=true[&accountId=…]
//
// Without externalId=true (the retired agent registration, whose role had an
// unconditional trust policy) it answers 410 Gone.
func GetRolePolicyHandler(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	if request.QueryStringParameters["externalId"] != "true" {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusGone,
			Headers:    map[string]string{"Content-Type": "application/json"},
			Body:       legacyRoleSetupGone,
		}, nil
	}
	env := strings.ToLower(os.Getenv("ENV"))
	if env == "" {
		env = "dev"
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       `{"error":"failed to generate role name"}`,
		}, nil
	}
	roleName := fmt.Sprintf("Pennsieve-Compute-%s-%s", env, hex.EncodeToString(suffix))

	// Get the Pennsieve provisioner account ID to build the trust policy
	cfg, err := utils.LoadAWSConfig(ctx)
	if err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       `{"error":"failed to load AWS config"}`,
		}, nil
	}
	stsClient := sts.NewFromConfig(cfg)
	identity, err := stsClient.GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       `{"error":"failed to get provisioner account ID"}`,
		}, nil
	}

	accountId := strings.ReplaceAll(strings.TrimSpace(request.QueryStringParameters["accountId"]), "-", "")
	if accountId != "" && !awsAccountIdPattern.MatchString(accountId) {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       `{"error":"accountId must be a 12-digit AWS account ID"}`,
		}, nil
	}
	resp, err := buildRoleConfig(roleName, *identity.Account, clients.NewRandomExternalId)
	if err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       `{"error":"failed to build role config"}`,
		}, nil
	}

	region := os.Getenv("REGION")
	if region == "" {
		region = "us-east-1"
	}
	resp.AccountId = accountId
	templateURL, err := cfnTemplateURL(ctx, s3.NewPresignClient(s3.NewFromConfig(cfg)))
	if err != nil {
		log.Printf("role-policy: %v", err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       `{"error":"failed to link the CloudFormation template"}`,
		}, nil
	}
	resp.CloudFormation = newCloudFormationSetup(templateURL, os.Getenv("CFN_TEMPLATE_VERSION"), region, resp)

	// Pennsieve remembers whom it gave the code to, for which role: only that
	// user can register that role with it (POST /accounts).
	userId, err := utils.GetUserIdFromRequest(request)
	if err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusUnauthorized,
			Body:       `{"error":"no user on the request"}`,
		}, nil
	}
	codes := store_dynamodb.NewRoleCodeStore(dynamodb.NewFromConfig(cfg), os.Getenv("ROLE_CODES_TABLE"))
	if err := issueRoleCode(ctx, codes, resp, userId, time.Now()); err != nil {
		log.Printf("role-policy: %v", err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       `{"error":"failed to issue the role's external id"}`,
		}, nil
	}

	body, err := json.Marshal(resp)
	if err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       `{"error":"failed to marshal role config"}`,
		}, nil
	}

	return events.APIGatewayV2HTTPResponse{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{"Content-Type": "application/json"},
		Body:       string(body),
	}, nil
}
