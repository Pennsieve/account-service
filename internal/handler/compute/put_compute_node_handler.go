package compute

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/pennsieve/account-service/internal/errors"
	"github.com/pennsieve/account-service/internal/models"
	"github.com/pennsieve/account-service/internal/runner"
	"github.com/pennsieve/account-service/internal/store_dynamodb"
	"github.com/pennsieve/account-service/internal/utils"
	"github.com/pennsieve/pennsieve-go-core/pkg/authorizer"
)

// PutComputeNodeHandler updates a compute node
// PUT /compute-nodes/{id}
//
// Required Permissions:
// - Must be the owner of the compute node OR
// - Must be the owner of the account associated with the compute node
// - If organization_id is provided, user must be a member of that organization
func PutComputeNodeHandler(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	handlerName := "PutComputeNodeHandler"
	uuid := request.PathParameters["id"]

	var updateRequest models.NodeUpdateRequest
	if err := json.Unmarshal([]byte(request.Body), &updateRequest); err != nil {
		log.Println(err.Error())
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrUnmarshaling),
		}, nil
	}

	cfg, err := utils.LoadAWSConfig(ctx)
	if err != nil {
		log.Println(err.Error())
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrConfig),
		}, nil
	}

	// Validate provisioner image against whitelist from SSM (using function from post_compute_nodes_handler.go)
	if err := validateProvisionerImage(ctx, cfg, updateRequest.ProvisionerImage); err != nil {
		log.Printf("Invalid provisioner image: %v", err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrBadRequest),
		}, nil
	}

	// Set defaults for provisioner image and tag if not provided
	if updateRequest.ProvisionerImage == "" {
		updateRequest.ProvisionerImage = "pennsieve/compute-node-aws-provisioner-v2"
	}
	if updateRequest.ProvisionerImageTag == "" {
		updateRequest.ProvisionerImageTag = resolveDefaultProvisionerTag(ctx, cfg, updateRequest.ProvisionerImage)
	}
	// Apply the operator-set maximum provisioner release (change control).
	gatedTag, err := gateProvisionerTag(ctx, getResolver(cfg), updateRequest.ProvisionerImage, updateRequest.ProvisionerImageTag)
	if err != nil {
		return provisionerTagErrorResponse(handlerName, err), nil
	}
	updateRequest.ProvisionerImageTag = gatedTag

	subIdStr := os.Getenv("SUBNET_IDS")
	SubNetIds := strings.Split(subIdStr, ",")
	cluster := os.Getenv("CLUSTER_ARN")
	SecurityGroup := os.Getenv("SECURITY_GROUP")
	envValue := os.Getenv("ENV")
	TaskDefContainerName := os.Getenv("TASK_DEF_CONTAINER_NAME")

	claims := authorizer.ParseClaims(request.RequestContext.Authorizer.Lambda)
	userId := claims.UserClaim.NodeId

	dynamoDBClient := dynamodb.NewFromConfig(cfg)
	computeNodesTable := os.Getenv("COMPUTE_NODES_TABLE")

	dynamo_store := store_dynamodb.NewNodeDatabaseStore(dynamoDBClient, computeNodesTable)
	computeNode, err := dynamo_store.GetById(ctx, uuid)
	if err != nil {
		log.Println(err.Error())
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrDynamoDB),
		}, nil
	}
	if (models.DynamoDBNode{}) == computeNode {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusNotFound,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrNoRecordsFound),
		}, nil
	}

	organizationId := computeNode.OrganizationNodeId()

	// Load account (needed for permission check and RoleName for Fargate task)
	accountsTable := os.Getenv("ACCOUNTS_TABLE")
	if accountsTable == "" {
		log.Println("ACCOUNTS_TABLE environment variable not set")
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrConfig),
		}, nil
	}

	accountStore := store_dynamodb.NewAccountDatabaseStore(dynamoDBClient, accountsTable)
	account, err := accountStore.GetById(ctx, computeNode.AccountUuid)
	if err != nil {
		log.Printf("Error fetching account %s: %v", computeNode.AccountUuid, err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrDynamoDB),
		}, nil
	}

	// Check update permissions: node owner, account owner, or org admin (if IsPublic) can update
	canUpdate := computeNode.UserId == userId ||
		((store_dynamodb.Account{}) != account && account.UserId == userId)

	if !canUpdate {
		canUpdate = checkAdminManageAccess(ctx, cfg, dynamoDBClient, userId, organizationId, computeNode.AccountUuid)
	}

	if !canUpdate {
		log.Printf("User %s does not have permission to update node %s (node owner: %s)", userId, uuid, computeNode.UserId)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusForbidden,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrForbidden),
		}, nil
	}

	// A node outside the service's region stays on a provisioner that keeps
	// it there, and without what isn't available there.
	interactiveAfter := computeNode.MaxInteractiveSessions > 0
	if updateRequest.MaxInteractiveSessions != nil {
		interactiveAfter = *updateRequest.MaxInteractiveSessions > 0
	}
	regionErr := regionProvisioner(cfg.Region, computeNode.NodeRegion, updateRequest.ProvisionerImage, updateRequest.ProvisionerImageTag)
	if regionErr == nil {
		regionErr = regionFeatures(cfg.Region, computeNode.NodeRegion, computeNode.DeploymentMode, computeNode.EnableLLMAccess, interactiveAfter)
	}
	if regionErr != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, regionErr),
		}, nil
	}

	// The node keeps its running version until the provisioner reports the
	// update done (handleUpdateComplete); until then it is Updating, with the
	// version it is moving to as pending.
	previousStatus := computeNode.Status
	computeNode.PendingProvisionerImage = updateRequest.ProvisionerImage
	computeNode.PendingProvisionerImageTag = updateRequest.ProvisionerImageTag
	computeNode.Status = "Updating"
	// Allow enabling/disabling interactive sessions on an existing node. Persist
	// before launch so the provisioner env (read from computeNode below) and the
	// stored record agree; >0 triggers the shared-infra ALB re-apply.
	if updateRequest.MaxInteractiveSessions != nil {
		computeNode.MaxInteractiveSessions = *updateRequest.MaxInteractiveSessions
	}
	// Refused (409) while another provisioner job is changing the node.
	if err := startProvisionerJob(ctx, dynamo_store, &computeNode, previousStatus, "UPDATE"); err != nil {
		return provisionerJobRefused(handlerName, err), nil
	}
	// No update is running when the task doesn't start: the node is as it was.
	abandon := func() {
		computeNode.PendingProvisionerImage = ""
		computeNode.PendingProvisionerImageTag = ""
		abandonProvisionerJob(ctx, dynamo_store, &computeNode, previousStatus)
	}

	// In test environment, skip ECS task execution and return mock response
	if envValue == "DOCKER" || envValue == "TEST" {
		log.Println("Test environment detected, skipping ECS task execution")

		m, err := json.Marshal(models.NodeResponse{
			Message: "Compute node update initiated",
		})
		if err != nil {
			log.Println(err.Error())
			return events.APIGatewayV2HTTPResponse{
				StatusCode: 500,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrMarshaling),
			}, nil
		}

		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusAccepted,
			Body:       string(m),
		}, nil
	}

	client := ecs.NewFromConfig(cfg)
	log.Printf("Initiating new Provisioning Fargate Task for UPDATE with image: %s:%s", updateRequest.ProvisionerImage, updateRequest.ProvisionerImageTag)

	computeNodeIdKey := "COMPUTE_NODE_ID"
	envKey := "ENV"
	organizationIdKey := "ORG_ID"
	organizationIdValue := computeNode.OrganizationId
	userIdKey := "USER_ID"
	// Always the node owner, not the requester: an org admin updating an
	// Admin Managed node must not become its owner (matches reprovision_phase2).
	userIdValue := computeNode.UserId
	actionKey := "ACTION"
	actionValue := "UPDATE"
	tableKey := "COMPUTE_NODES_TABLE"
	tableValue := computeNodesTable
	accountIdKey := "ACCOUNT_ID"
	accountIdValue := computeNode.AccountId
	accountTypeKey := "ACCOUNT_TYPE"
	accountTypeValue := computeNode.AccountType
	accountUuidKey := "UUID"
	accountUuidValue := computeNode.AccountUuid

	// Update parameters from request
	wmTagKey := "WM_TAG"
	wmTagValue := updateRequest.WorkflowManagerTag
	if wmTagValue == "" {
		wmTagValue = computeNode.WorkflowManagerTag
	}

	wmCpuKey := "WM_CPU"
	wmCpuValue := strconv.Itoa(updateRequest.WorkflowManagerCpu)
	if updateRequest.WorkflowManagerCpu == 0 {
		wmCpuValue = "2048" // default value
	}

	wmMemoryKey := "WM_MEMORY"
	wmMemoryValue := strconv.Itoa(updateRequest.WorkflowManagerMemory)
	if updateRequest.WorkflowManagerMemory == 0 {
		wmMemoryValue = "4096" // default value
	}

	authTypeKey := "AUTH_TYPE"
	authTypeValue := updateRequest.AuthorizationType
	if authTypeValue == "" {
		authTypeValue = "NONE" // default value
	}

	nodeIdentifierKey := "NODE_IDENTIFIER"
	nodeIdentifierValue := computeNode.Identifier
	// For nodes that don't have a stored Identifier, derive from UUID
	if nodeIdentifierValue == "" {
		nodeIdentifierValue = uuid[:8]
	}
	nodeNameKey := "NODE_NAME"
	nodeNameValue := computeNode.Name
	provisionerImageKey := "PROVISIONER_IMAGE"
	provisionerImageValue := updateRequest.ProvisionerImage
	provisionerImageTagKey := "PROVISIONER_IMAGE_TAG"
	provisionerImageTagValue := updateRequest.ProvisionerImageTag
	deploymentModeKey := "DEPLOYMENT_MODE"
	deploymentModeValue := computeNode.DeploymentMode
	if deploymentModeValue == "" {
		deploymentModeValue = "basic"
	}
	runDataStoreKey := "RUN_DATA_STORE"
	runDataStoreValue := computeNode.RunDataStore
	enableLLMAccessKey := "ENABLE_LLM_ACCESS"
	enableLLMAccessValue := "false"
	if computeNode.EnableLLMAccess {
		enableLLMAccessValue = "true"
	}
	maxGpuInstancesKey := "MAX_GPU_INSTANCES"
	maxGpuInstancesValue := strconv.Itoa(computeNode.MaxGpuInstances)
	gpuTierKey := "GPU_TIER"
	gpuTierValue := computeNode.GpuTier

	// Interactive (Jupyter) sessions — sourced from the (possibly updated) node
	// record. >0 enables the shared-infra ALB re-apply + DNS delegation. Leaving
	// ACCOUNT_KEY unset lets the provisioner default it to the AWS account id.
	maxInteractiveSessionsKey := "MAX_INTERACTIVE_SESSIONS"
	maxInteractiveSessionsValue := strconv.Itoa(computeNode.MaxInteractiveSessions)
	enableInteractiveKey := "ENABLE_INTERACTIVE"
	enableInteractiveValue := "false"
	if computeNode.MaxInteractiveSessions > 0 {
		enableInteractiveValue = "true"
	}

	roleNameKey := "ROLE_NAME"
	roleNameValue := account.RoleName
	externalIdKey := "EXTERNAL_ID"
	externalIdValue := account.ExternalId
	provisionerJobIdKey := "PROVISIONER_JOB_ID"
	provisionerJobIdValue := computeNode.ProvisionerJobId

	// Create a dynamic task definition with the custom provisioner image (using function from post_compute_nodes_handler.go)
	dynamicTaskDef, err := createDynamicTaskDefinition(ctx, cfg, client, updateRequest.ProvisionerImage, updateRequest.ProvisionerImageTag, envValue)
	if err != nil {
		log.Printf("Error creating dynamic task definition: %v", err)
		abandon()
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrRunningFargateTask),
		}, nil
	}
	TaskDefinitionArn := *dynamicTaskDef.TaskDefinitionArn

	runTaskIn := &ecs.RunTaskInput{
		TaskDefinition: aws.String(TaskDefinitionArn),
		Cluster:        aws.String(cluster),
		NetworkConfiguration: &types.NetworkConfiguration{
			AwsvpcConfiguration: &types.AwsVpcConfiguration{
				Subnets:        SubNetIds,
				SecurityGroups: []string{SecurityGroup},
				AssignPublicIp: types.AssignPublicIpEnabled,
			},
		},
		Overrides: &types.TaskOverride{
			ContainerOverrides: []types.ContainerOverride{
				{
					Name: &TaskDefContainerName,
					Environment: []types.KeyValuePair{
						{
							Name:  &computeNodeIdKey,
							Value: &uuid,
						},
						{
							Name:  &envKey,
							Value: &envValue,
						},
						{
							Name:  &actionKey,
							Value: &actionValue,
						},
						{
							Name:  &tableKey,
							Value: &tableValue,
						},
						{
							Name:  &organizationIdKey,
							Value: &organizationIdValue,
						},
						{
							Name:  &userIdKey,
							Value: &userIdValue,
						},
						{
							Name:  &accountIdKey,
							Value: &accountIdValue,
						},
						{
							Name:  &accountUuidKey,
							Value: &accountUuidValue,
						},
						{
							Name:  &accountTypeKey,
							Value: &accountTypeValue,
						},
						{
							Name:  &wmTagKey,
							Value: &wmTagValue,
						},
						{
							Name:  &wmCpuKey,
							Value: &wmCpuValue,
						},
						{
							Name:  &wmMemoryKey,
							Value: &wmMemoryValue,
						},
						{
							Name:  &authTypeKey,
							Value: &authTypeValue,
						},
						{
							Name:  &nodeIdentifierKey,
							Value: &nodeIdentifierValue,
						},
						{
							Name:  &nodeNameKey,
							Value: &nodeNameValue,
						},
						{
							Name:  &provisionerImageKey,
							Value: &provisionerImageValue,
						},
						{
							Name:  &provisionerImageTagKey,
							Value: &provisionerImageTagValue,
						},
						{
							Name:  &deploymentModeKey,
							Value: &deploymentModeValue,
						},
						{
							Name:  &enableLLMAccessKey,
							Value: &enableLLMAccessValue,
						},
						{
							Name:  &runDataStoreKey,
							Value: &runDataStoreValue,
						},
						{
							Name:  &maxGpuInstancesKey,
							Value: &maxGpuInstancesValue,
						},
						{
							Name:  &gpuTierKey,
							Value: &gpuTierValue,
						},
						{
							Name:  &maxInteractiveSessionsKey,
							Value: &maxInteractiveSessionsValue,
						},
						{
							Name:  &enableInteractiveKey,
							Value: &enableInteractiveValue,
						},
						{
							Name:  &roleNameKey,
							Value: &roleNameValue,
						},
						{
							Name:  &externalIdKey,
							Value: &externalIdValue,
						},
						{
							Name:  &provisionerJobIdKey,
							Value: &provisionerJobIdValue,
						},
					},
				},
			},
		},
		LaunchType: types.LaunchTypeFargate,
	}

	runTaskIn.Overrides.ContainerOverrides[0].Environment = append(runTaskIn.Overrides.ContainerOverrides[0].Environment, nodeRegionEnv(computeNode.NodeRegion)...)
	taskRunner := runner.NewECSTaskRunner(client, runTaskIn)
	if err := taskRunner.Run(ctx); err != nil {
		log.Println(err)
		abandon()
		return events.APIGatewayV2HTTPResponse{
			StatusCode: 500,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrRunningFargateTask),
		}, nil
	}

	m, err := json.Marshal(models.NodeResponse{
		Message: "Compute node update initiated",
	})
	if err != nil {
		log.Println(err.Error())
		return events.APIGatewayV2HTTPResponse{
			StatusCode: 500,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrMarshaling),
		}, nil
	}

	return events.APIGatewayV2HTTPResponse{
		StatusCode: http.StatusAccepted,
		Body:       string(m),
	}, nil
}
