package compute

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

const testTemplateURL = "https://pennsieve-dev-cloudformation-templates-use1.s3.us-east-1.amazonaws.com/cfn/pennsieve-compute-role/v3.yaml"

func testSetupResponse() roleConfigResponse {
	return roleConfigResponse{
		RoleName:           "Pennsieve-Compute-dev-1a2b3c4d",
		ExternalId:         "pn-0123456789abcdef0123456789abcdef",
		PennsieveAccountId: "123456789012",
		AccountId:          "210987654321",
	}
}

func TestCloudFormationSetup_QuickCreateUrl(t *testing.T) {
	cf := newCloudFormationSetup(testTemplateURL, "3", "us-east-1", testSetupResponse())
	if cf == nil {
		t.Fatal("want a CloudFormation setup")
	}
	if cf.TemplateUrl != testTemplateURL || cf.TemplateVersion != "3" {
		t.Fatalf("template %q v%q", cf.TemplateUrl, cf.TemplateVersion)
	}
	prefix := "https://console.aws.amazon.com/cloudformation/home?region=us-east-1#/stacks/quickcreate?"
	if !strings.HasPrefix(cf.QuickCreateUrl, prefix) {
		t.Fatalf("quick-create URL %q", cf.QuickCreateUrl)
	}
	// The part after the fragment's "?" is a query the console reads.
	q, err := url.ParseQuery(strings.TrimPrefix(cf.QuickCreateUrl, prefix))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"templateURL":              testTemplateURL,
		"stackName":                "Pennsieve-Compute-dev-1a2b3c4d",
		"param_RoleName":           "Pennsieve-Compute-dev-1a2b3c4d",
		"param_ExternalId":         "pn-0123456789abcdef0123456789abcdef",
		"param_PennsieveAccountId": "123456789012",
		"param_AccountId":          "210987654321",
	}
	for k, v := range want {
		if q.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, q.Get(k), v)
		}
	}
	// The template URL is encoded, so its own "/" and ":" don't end the fragment's query.
	if !strings.Contains(cf.QuickCreateUrl, "templateURL=https%3A%2F%2Fpennsieve-dev") {
		t.Errorf("template URL not encoded: %q", cf.QuickCreateUrl)
	}
}

func TestCloudFormationSetup_CloudShellCommand(t *testing.T) {
	cf := newCloudFormationSetup(testTemplateURL, "3", "us-east-1", testSetupResponse())
	want := "aws cloudformation create-stack --region us-east-1 --stack-name Pennsieve-Compute-dev-1a2b3c4d" +
		" --template-url '" + testTemplateURL + "' --parameters" +
		" ParameterKey=RoleName,ParameterValue=Pennsieve-Compute-dev-1a2b3c4d" +
		" ParameterKey=ExternalId,ParameterValue=pn-0123456789abcdef0123456789abcdef" +
		" ParameterKey=PennsieveAccountId,ParameterValue=123456789012" +
		" ParameterKey=AccountId,ParameterValue=210987654321" +
		" --capabilities CAPABILITY_NAMED_IAM"
	if cf.CloudShellCommand != want {
		t.Fatalf("command\n %s\nwant\n %s", cf.CloudShellCommand, want)
	}
}

// No template published, or a legacy role setup (no external ID): no CloudFormation.
func TestCloudFormationSetup_LeftOut(t *testing.T) {
	if newCloudFormationSetup("", "3", "us-east-1", testSetupResponse()) != nil {
		t.Error("without CFN_TEMPLATE_URL there should be no CloudFormation setup")
	}
	legacy := testSetupResponse()
	legacy.ExternalId = ""
	if newCloudFormationSetup(testTemplateURL, "3", "us-east-1", legacy) != nil {
		t.Error("a role setup without an external ID can't use the template")
	}
}

type fakePresigner struct {
	got *s3.GetObjectInput
	ttl time.Duration
}

func (f *fakePresigner) PresignGetObject(_ context.Context, in *s3.GetObjectInput, optFns ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error) {
	f.got = in
	var o s3.PresignOptions
	for _, fn := range optFns {
		fn(&o)
	}
	f.ttl = o.Expires
	return &v4.PresignedHTTPRequest{URL: "https://bucket.s3.amazonaws.com/key?X-Amz-Signature=abc&X-Amz-Expires=3600"}, nil
}

// A public bucket: the published URL as it is, nothing signed.
func TestCfnTemplateURL_Public(t *testing.T) {
	t.Setenv("CFN_TEMPLATE_URL", testTemplateURL)
	f := &fakePresigner{}
	got, err := cfnTemplateURL(context.Background(), f)
	if err != nil || got != testTemplateURL || f.got != nil {
		t.Fatalf("got %q, %v; presigned %v", got, err, f.got)
	}
}

// A private bucket (clin: account-wide S3 Block Public Access): a link
// presigned for the template object, valid for templateURLLifetime.
func TestCfnTemplateURL_Presigned(t *testing.T) {
	t.Setenv("CFN_TEMPLATE_URL", testTemplateURL)
	t.Setenv("CFN_TEMPLATE_BUCKET", "pennsieve-clin-cloudformation-templates-use1")
	t.Setenv("CFN_TEMPLATE_KEY", "cfn/pennsieve-compute-role/v4.yaml")
	f := &fakePresigner{}
	got, err := cfnTemplateURL(context.Background(), f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "X-Amz-Signature=") {
		t.Errorf("got %q, want the presigned link", got)
	}
	if *f.got.Bucket != "pennsieve-clin-cloudformation-templates-use1" || *f.got.Key != "cfn/pennsieve-compute-role/v4.yaml" {
		t.Errorf("presigned s3://%s/%s", *f.got.Bucket, *f.got.Key)
	}
	if f.ttl != templateURLLifetime {
		t.Errorf("expires in %v, want %v", f.ttl, templateURLLifetime)
	}
	// The quick-create link and the command carry the signed URL intact.
	cf := newCloudFormationSetup(got, "4", "us-east-1", testSetupResponse())
	if !strings.Contains(cf.CloudShellCommand, "--template-url '"+got+"'") {
		t.Errorf("command %q", cf.CloudShellCommand)
	}
	q, _ := url.ParseQuery(strings.SplitN(cf.QuickCreateUrl, "quickcreate?", 2)[1])
	if q.Get("templateURL") != got {
		t.Errorf("quick-create templateURL %q", q.Get("templateURL"))
	}
}

// The response names the account the role trusts.
func TestBuildRoleConfig_PennsieveAccountId(t *testing.T) {
	withId, err := buildRoleConfig("r", "123456789012", func() (string, error) { return "pn-0123456789abcdef0123456789abcdef", nil })
	if err != nil || withId.PennsieveAccountId != "123456789012" {
		t.Fatalf("got %q, %v", withId.PennsieveAccountId, err)
	}
}

// A role setup without an external ID (the retired agent registration) is
// gone, before anything is issued.
func TestGetRolePolicy_WithoutExternalIdGone(t *testing.T) {
	for _, q := range []map[string]string{nil, {"externalId": "false"}} {
		resp, err := GetRolePolicyHandler(context.Background(), events.APIGatewayV2HTTPRequest{QueryStringParameters: q})
		if err != nil || resp.StatusCode != http.StatusGone {
			t.Fatalf("%v: got %d, %v", q, resp.StatusCode, err)
		}
		if !strings.Contains(resp.Body, "Connect AWS account") {
			t.Fatalf("body %s", resp.Body)
		}
	}
}

// Without the account being connected, the console asks for it (no empty
// param_AccountId), and the command has a placeholder to replace.
func TestCloudFormationSetup_WithoutAccountId(t *testing.T) {
	resp := testSetupResponse()
	resp.AccountId = ""
	cf := newCloudFormationSetup(testTemplateURL, "3", "us-east-1", resp)
	if strings.Contains(cf.QuickCreateUrl, "param_AccountId") {
		t.Errorf("quick-create URL %q has an empty account id", cf.QuickCreateUrl)
	}
	if !strings.Contains(cf.CloudShellCommand, "ParameterKey=AccountId,ParameterValue=<your-aws-account-id>") {
		t.Errorf("command %q", cf.CloudShellCommand)
	}
}
