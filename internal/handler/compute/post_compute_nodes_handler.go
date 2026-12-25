package compute

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	"github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/google/uuid"
	"github.com/pennsieve/account-service/internal/errors"
	"github.com/pennsieve/account-service/internal/models"
	"github.com/pennsieve/account-service/internal/runner"
	"github.com/pennsieve/account-service/internal/service"
	"github.com/pennsieve/account-service/internal/store_dynamodb"
	"github.com/pennsieve/account-service/internal/store_postgres"
	"github.com/pennsieve/account-service/internal/utils"
	"github.com/pennsieve/pennsieve-go-core/pkg/authorizer"
)

// getWhitelistedProvisionerImages fetches the allowed provisioner images from SSM
func getWhitelistedProvisionerImages(ctx context.Context, cfg aws.Config) ([]string, error) {
	ssmClient := ssm.NewFromConfig(cfg)

	// Use environment-specific SSM parameter path
	envName := os.Getenv("ENV")
	if envName == "" {
		envName = "dev" // Default fallback
	}

	paramName := fmt.Sprintf("/%s/account-service/provisioner-images-whitelist", envName)

	result, err := ssmClient.GetParameter(ctx, &ssm.GetParameterInput{
		Name: aws.String(paramName),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to get provisioner images whitelist from SSM parameter %s: %w", paramName, err)
	}

	if result.Parameter == nil || result.Parameter.Value == nil {
		return nil, fmt.Errorf("empty parameter value for provisioner images whitelist")
	}

	// Split the comma-separated list of allowed images
	images := strings.Split(*result.Parameter.Value, ",")

	// Trim whitespace from each image name
	var trimmedImages []string
	for _, img := range images {
		trimmed := strings.TrimSpace(img)
		if trimmed != "" {
			trimmedImages = append(trimmedImages, trimmed)
		}
	}

	return trimmedImages, nil
}

// validateProvisionerImage checks if the provided image is in the whitelist
func validateProvisionerImage(ctx context.Context, cfg aws.Config, image string) error {
	if image == "" {
		return nil // Empty image will be set to default
	}

	allowedImages, err := getWhitelistedProvisionerImages(ctx, cfg)
	if err != nil {
		return fmt.Errorf("failed to get allowed provisioner images: %w", err)
	}

	for _, allowedImage := range allowedImages {
		if image == allowedImage {
			return nil // Image is allowed
		}
	}

	return fmt.Errorf("provisioner image '%s' is not in whitelist", image)
}

// createDynamicTaskDefinition creates or reuses an ECS task definition with a custom provisioner image
func createDynamicTaskDefinition(ctx context.Context, cfg aws.Config, client *ecs.Client, image, tag, envName string) (*types.TaskDefinition, error) {
	// Get the base task definition configuration from environment variables
	baseTaskDefArn := os.Getenv("TASK_DEF_ARN")
	if baseTaskDefArn == "" {
		return nil, fmt.Errorf("TASK_DEF_ARN environment variable not set")
	}

	// Get existing task definition to copy settings
	describeResult, err := client.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{
		TaskDefinition: aws.String(baseTaskDefArn),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to describe base task definition: %w", err)
	}

	baseDef := describeResult.TaskDefinition
	if baseDef == nil || len(baseDef.ContainerDefinitions) == 0 {
		return nil, fmt.Errorf("base task definition has no container definitions")
	}

	imageRef, tag, err := provisionerImageRef(ctx, cfg, image, tag)
	if err != nil {
		return nil, err
	}

	// Create a new container definition with the custom image
	newContainerDef := baseDef.ContainerDefinitions[0] // Copy the first container
	newContainerDef.Image = aws.String(imageRef)
	if os.Getenv("PROVISIONER_IMAGE_REGISTRY") != "" {
		newContainerDef.RepositoryCredentials = nil // ECR pulls use the execution role
	}

	// Create a unique family name for the dynamic task definition
	sanitizedTag := strings.ReplaceAll(tag, ".", "-")
	familyName := fmt.Sprintf("%s-custom-%s-%s", *baseDef.Family, strings.ReplaceAll(image, "/", "-"), sanitizedTag)

	// Check if a valid task definition for this image already exists
	existingTaskDef, err := findExistingTaskDefinition(ctx, client, familyName, baseDef, newContainerDef)
	if err != nil {
		log.Printf("Error checking for existing task definition: %v", err)
		// Continue with creating a new one
	} else if existingTaskDef != nil {
		log.Printf("Reusing existing task definition: %s with image %s", *existingTaskDef.TaskDefinitionArn, imageRef)
		return existingTaskDef, nil
	}

	// Create the new task definition
	registerInput := &ecs.RegisterTaskDefinitionInput{
		Family:                  aws.String(familyName),
		ContainerDefinitions:    []types.ContainerDefinition{newContainerDef},
		RequiresCompatibilities: baseDef.RequiresCompatibilities,
		NetworkMode:             baseDef.NetworkMode,
		Cpu:                     baseDef.Cpu,
		Memory:                  baseDef.Memory,
		TaskRoleArn:             baseDef.TaskRoleArn,
		ExecutionRoleArn:        baseDef.ExecutionRoleArn,
		Volumes:                 baseDef.Volumes,
	}

	registerResult, err := client.RegisterTaskDefinition(ctx, registerInput)
	if err != nil {
		return nil, fmt.Errorf("failed to register dynamic task definition: %w", err)
	}

	log.Printf("Created new dynamic task definition: %s with image %s", *registerResult.TaskDefinition.TaskDefinitionArn, imageRef)
	return registerResult.TaskDefinition, nil
}

// findExistingTaskDefinition checks if a task definition family already exists and returns the latest active revision.
// It validates that the cached definition matches the base definition and the wanted container to detect configuration drift.
func findExistingTaskDefinition(ctx context.Context, client *ecs.Client, familyName string, baseDef *types.TaskDefinition, container types.ContainerDefinition) (*types.TaskDefinition, error) {
	// Try to describe the latest task definition for this family
	describeResult, err := client.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{
		TaskDefinition: aws.String(familyName),
	})
	if err != nil {
		return nil, err
	}

	taskDef := describeResult.TaskDefinition
	if taskDef == nil {
		return nil, nil
	}

	if taskDef.Status != types.TaskDefinitionStatusActive {
		return nil, nil
	}

	// Validate task-level fields match the base definition
	if taskDef.NetworkMode != baseDef.NetworkMode ||
		!reflect.DeepEqual(taskDef.Cpu, baseDef.Cpu) ||
		!reflect.DeepEqual(taskDef.Memory, baseDef.Memory) ||
		!reflect.DeepEqual(taskDef.TaskRoleArn, baseDef.TaskRoleArn) ||
		!reflect.DeepEqual(taskDef.ExecutionRoleArn, baseDef.ExecutionRoleArn) ||
		!reflect.DeepEqual(taskDef.RequiresCompatibilities, baseDef.RequiresCompatibilities) ||
		!reflect.DeepEqual(taskDef.Volumes, baseDef.Volumes) {
		log.Printf("Cached task definition %s has drifted from base - creating new revision", familyName)
		return nil, nil
	}

	// Validate the container matches, image included: a family cached with a
	// Docker Hub image must not be reused once images come from ECR.
	if len(taskDef.ContainerDefinitions) == 0 {
		return nil, nil
	}

	if !reflect.DeepEqual(taskDef.ContainerDefinitions[0], container) {
		log.Printf("Cached task definition %s container config has drifted from base - creating new revision", familyName)
		return nil, nil
	}

	return taskDef, nil
}

// PostComputeNodesHandler creates a new compute node
// POST /compute-nodes
//
// Required Permissions:
// - For organization-independent nodes: Must be the account owner
// - For organization nodes with isPublic=false: Must be the account owner
// - For organization nodes with isPublic=true: Must be a workspace admin in the organization
// newNodeRunDataStore is where a new node keeps its runs' data: always S3.
// Nodes created before keep what they have until switched (update-config).
const newNodeRunDataStore = "s3"

func PostComputeNodesHandler(ctx context.Context, request events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	handlerName := "PostComputeNodesHandler"
	var req models.CreateComputeNodeRequest
	if err := json.Unmarshal([]byte(request.Body), &req); err != nil {
		log.Println(err.Error())
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrUnmarshaling),
		}, nil
	}

	envValue := os.Getenv("ENV") // this is either DEV or PROD

	TaskDefinitionArn := os.Getenv("TASK_DEF_ARN")
	subIdStr := os.Getenv("SUBNET_IDS")
	SubNetIds := strings.Split(subIdStr, ",")
	cluster := os.Getenv("CLUSTER_ARN")
	SecurityGroup := os.Getenv("SECURITY_GROUP")

	TaskDefContainerName := os.Getenv("TASK_DEF_CONTAINER_NAME")

	claims := authorizer.ParseClaims(request.RequestContext.Authorizer.Lambda)
	userIntId := claims.UserClaim.Id
	userId := claims.UserClaim.NodeId

	// The organization named in the request owns the node, or the caller
	// when it names none (an organization-independent node).
	organizationId := req.OrganizationId
	nodeTenant, err := models.NodeTenant(organizationId, userId)
	if err != nil {
		log.Printf("Invalid tenant for new node (organization %q, user %q): %v", organizationId, userId, err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrInvalidOrganizationIdFormat),
		}, nil
	}

	// Get the account UUID from the request
	accountUuid := req.AccountId
	if accountUuid == "" {
		log.Printf("AccountId is required")
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrBadRequest),
		}, nil
	}

	// Check account ownership and workspace enablement
	cfg, err := utils.LoadAWSConfig(ctx)
	if err != nil {
		log.Println(err.Error())
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusInternalServerError,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrConfig),
		}, nil
	}

	// Validate provisioner image against whitelist from SSM
	if err := validateProvisionerImage(ctx, cfg, req.ProvisionerImage); err != nil {
		log.Printf("Invalid provisioner image: %v", err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrBadRequest),
		}, nil
	}

	// Set defaults for provisioner image and tag if not provided
	if req.ProvisionerImage == "" {
		req.ProvisionerImage = "pennsieve/compute-node-aws-provisioner-v2"
	}
	if req.ProvisionerImageTag == "" {
		req.ProvisionerImageTag = resolveDefaultProvisionerTag(ctx, cfg, req.ProvisionerImage)
	}
	// Apply the operator-set maximum provisioner release (change control).
	gatedTag, err := gateProvisionerTag(ctx, getResolver(cfg), req.ProvisionerImage, req.ProvisionerImageTag)
	if err != nil {
		return provisionerTagErrorResponse(handlerName, err), nil
	}
	req.ProvisionerImageTag = gatedTag

	// Default deploymentMode to "basic" if not provided
	if req.DeploymentMode == "" {
		req.DeploymentMode = "basic"
	}

	// In secure/compliant modes, LLM access requires BAA acknowledgement
	if req.EnableLLMAccess && (req.DeploymentMode == "secure" || req.DeploymentMode == "compliant") {
		if !req.LlmBaaAcknowledged {
			log.Printf("LLM access requested in %s mode without BAA acknowledgement", req.DeploymentMode)
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusBadRequest,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrLLMBaaRequired),
			}, nil
		}
	}

	// A node outside the service's own region: only where allowed, on a
	// provisioner that deploys it there, without what isn't available there.
	req.Region = strings.TrimSpace(req.Region)
	regionErr := validateNodeRegion(cfg.Region, req.Region)
	if regionErr == nil {
		regionErr = regionProvisioner(cfg.Region, req.Region, req.ProvisionerImage, req.ProvisionerImageTag)
	}
	if regionErr == nil {
		regionErr = regionFeatures(cfg.Region, req.Region, req.DeploymentMode, req.EnableLLMAccess, resolveIntPtr(req.MaxInteractiveSessions, 0) > 0)
	}
	if err := regionErr; err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, err),
		}, nil
	}

	dynamoDBClient := dynamodb.NewFromConfig(cfg)
	accountsTable := os.Getenv("ACCOUNTS_TABLE")
	accountStore := store_dynamodb.NewAccountDatabaseStore(dynamoDBClient, accountsTable)

	// Get the account to check ownership
	account, err := accountStore.GetById(ctx, accountUuid)
	if err != nil {
		log.Printf("Error getting account: %v", err)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusNotFound,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrNotFound),
		}, nil
	}

	// Check if account exists (empty struct indicates not found)
	if (store_dynamodb.Account{}) == account {
		log.Printf("Account not found: %s", accountUuid)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusNotFound,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrNotFound),
		}, nil
	}

	// A region is an AWS region: only a node in an AWS account has one.
	if err := regionForAccount(account.AccountType, req.Region); err != nil {
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusBadRequest,
			Body:       errors.ComputeHandlerError(handlerName, err),
		}, nil
	}

	// When organizationId is omitted, only the account owner can create a node
	// (no workspace context, so enablement and admin-on-public paths don't apply).
	if organizationId == "" && account.UserId != userId {
		log.Printf("User %s is not the owner of account %s (owner: %s)", userId, accountUuid, account.UserId)
		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusForbidden,
			Body:       errors.ComputeHandlerError(handlerName, errors.ErrOnlyAccountOwnerCanCreateNodes),
		}, nil
	}

	// If organizationId is provided, check workspace enablement and permissions
	if organizationId != "" {
		// Validate organization ID format
		if !strings.HasPrefix(organizationId, "N:organization:") {
			log.Printf("Invalid organization ID format: %s (expected format: N:organization:uuid)", organizationId)
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusBadRequest,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrInvalidOrganizationIdFormat),
			}, nil
		}

		// Check if account has workspace enablement for this organization
		enablementTable := os.Getenv("ACCOUNT_WORKSPACE_TABLE")
		if enablementTable == "" {
			log.Printf("ACCOUNT_WORKSPACE_TABLE not configured")
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusInternalServerError,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrConfig),
			}, nil
		}

		workspaceStore := store_dynamodb.NewAccountWorkspaceStore(dynamoDBClient, enablementTable)
		enablement, err := workspaceStore.Get(ctx, accountUuid, organizationId)
		if err != nil {
			log.Printf("Account %s is not enabled for workspace %s", accountUuid, organizationId)
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusForbidden,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrAccountNotEnabledForWorkspace),
			}, nil
		}

		// Check if enablement record exists (workspaceStore.Get returns empty struct when not found)
		if enablement.AccountUuid == "" || enablement.WorkspaceId == "" {
			log.Printf("Account %s is not enabled for workspace %s (no enablement record found)", accountUuid, organizationId)
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusForbidden,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrAccountNotEnabledForWorkspace),
			}, nil
		}

		// Check if user can create nodes based on isPublic flag
		// First check if user is the account owner - account owners can always create nodes
		if account.UserId == userId {
			// Account owner can always create nodes, regardless of isPublic flag
		} else if !enablement.IsPublic {
			// For private accounts, only the account owner can create nodes
			log.Printf("User %s is not the owner of account %s (owner: %s)", userId, accountUuid, account.UserId)
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusForbidden,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrOnlyAccountOwnerCanCreateNodes),
			}, nil
		} else if !enablement.EnableCompute {
			// Compute is not enabled for admins on this workspace
			log.Printf("Compute not enabled for workspace %s on account %s", organizationId, accountUuid)
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusForbidden,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrComputeNotEnabledForWorkspace),
			}, nil
		} else {
			// When isPublic is true and user is not the account owner, user must be a workspace admin
			// Use container to get PostgreSQL connection
			appContainer, err := utils.GetContainer(ctx, cfg)
			if err != nil {
				log.Printf("Error getting container: %v", err)
				return events.APIGatewayV2HTTPResponse{
					StatusCode: http.StatusInternalServerError,
					Body:       errors.ComputeHandlerError(handlerName, errors.ErrConfig),
				}, nil
			}

			db := appContainer.PostgresDB()
			if db == nil {
				log.Printf("PostgreSQL connection required but unavailable for admin check: user=%s, organization=%s, account=%s (isPublic=true)",
					userId, organizationId, accountUuid)
				return events.APIGatewayV2HTTPResponse{
					StatusCode: http.StatusInternalServerError,
					Body:       errors.ComputeHandlerError(handlerName, errors.ErrConfig),
				}, nil
			}

			orgStore := store_postgres.NewPostgresOrganizationStore(db)

			// Get numeric organization ID from node ID format
			orgIdInt, err := orgStore.GetOrganizationIdByNodeId(ctx, organizationId)
			if err != nil {
				log.Printf("Invalid organization ID or organization not found: %s, error: %v", organizationId, err)
				return events.APIGatewayV2HTTPResponse{
					StatusCode: http.StatusBadRequest,
					Body:       errors.ComputeHandlerError(handlerName, errors.ErrOrganizationNotFound),
				}, nil
			}

			// Check if user is an admin in the organization (permission_bit >= 16)
			// userIntId is already the numeric user ID from claims.UserClaim.Id
			isAdmin, err := orgStore.CheckUserIsOrganizationAdmin(ctx, userIntId, orgIdInt)
			if err != nil {
				log.Printf("Error checking organization admin access: %v", err)
				return events.APIGatewayV2HTTPResponse{
					StatusCode: http.StatusInternalServerError,
					Body:       errors.ComputeHandlerError(handlerName, errors.ErrCheckingAccess),
				}, nil
			}

			if !isAdmin {
				log.Printf("User %s is not an admin in organization %s", userId, organizationId)
				return events.APIGatewayV2HTTPResponse{
					StatusCode: http.StatusForbidden,
					Body:       errors.ComputeHandlerError(handlerName, errors.ErrOnlyWorkspaceAdminsCanCreateNodes),
				}, nil
			}
		}
	}

	// Generate a UUID for the new node
	nodeUuid := uuid.New().String()

	// Node identifier is used in Terraform for infrastructure resource naming.
	// Use the first 8 characters of the UUID (32 bits of randomness).
	nodeIdentifier := nodeUuid[:8]

	// Create the node in DynamoDB with PENDING status before starting the task
	computeNodesTable := os.Getenv("COMPUTE_NODES_TABLE")
	var nodeStore store_dynamodb.NodeStore
	var pendingNode models.DynamoDBNode
	if computeNodesTable != "" {
		nodeStore = store_dynamodb.NewNodeDatabaseStore(dynamoDBClient, computeNodesTable)

		// Create node with PENDING status
		pendingNode = models.DynamoDBNode{
			Uuid:                   nodeUuid,
			Name:                   req.Name,
			Description:            req.Description,
			ComputeNodeGatewayUrl:  "", // Will be filled when provisioning completes
			EfsId:                  "", // Will be filled when provisioning completes
			QueueUrl:               "", // Will be filled when provisioning completes
			Env:                    envValue,
			AccountUuid:            accountUuid,
			AccountId:              account.AccountId,
			AccountType:            account.AccountType,
			CreatedAt:              time.Now().UTC().String(),
			Tenant:                 nodeTenant,
			UserId:                 userId,
			Identifier:             nodeIdentifier,
			WorkflowManagerTag:     req.ProvisionerImageTag,
			ProvisionerImage:       req.ProvisionerImage,
			ProvisionerImageTag:    req.ProvisionerImageTag,
			DeploymentMode:         req.DeploymentMode,
			EnableLLMAccess:        req.EnableLLMAccess,
			LlmBaaAcknowledged:     req.LlmBaaAcknowledged,
			MaxGpuInstances:        resolveIntPtr(req.MaxGpuInstances, defaultMaxGpuInstances),
			GpuTier:                resolveStringPtr(req.GpuTier, "small"),
			MaxInteractiveSessions: resolveIntPtr(req.MaxInteractiveSessions, 0),
			RunDataStore:           newNodeRunDataStore,
			NodeRegion:             req.Region,
			Status:                 "Pending", // New Pending status
		}
		// The create is the node's first provisioner job: no other can start
		// (an update or delete) until it reports.
		if launchesProvisioner() {
			pendingNode.ProvisionerJobId = uuid.New().String()
			pendingNode.ProvisionerJobAction = "CREATE"
			pendingNode.ProvisionerJobStartedAt = time.Now().Unix()
		}

		err = nodeStore.Put(ctx, pendingNode)
		if err != nil {
			log.Printf("Error creating pending node in DynamoDB: %v", err)
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusInternalServerError,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrCreatingNode),
			}, nil
		}
		log.Printf("Created pending node %s in DynamoDB", nodeUuid)
	}

	// Skip AWS ECS task creation in test environments
	if envValue != "DOCKER" && envValue != "TEST" {
		client := ecs.NewFromConfig(cfg)
		log.Printf("Initiating new Provisioning Fargate Task with image: %s:%s", req.ProvisionerImage, req.ProvisionerImageTag)

		// Create a dynamic task definition with the custom provisioner image
		dynamicTaskDef, err := createDynamicTaskDefinition(ctx, cfg, client, req.ProvisionerImage, req.ProvisionerImageTag, envValue)
		if err != nil {
			log.Printf("Error creating dynamic task definition: %v", err)
			if nodeStore != nil {
				abandonProvisionerJob(ctx, nodeStore, &pendingNode, pendingNode.Status)
			}
			return events.APIGatewayV2HTTPResponse{
				StatusCode: http.StatusInternalServerError,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrRunningFargateTask),
			}, nil
		}
		TaskDefinitionArn = *dynamicTaskDef.TaskDefinitionArn
		envKey := "ENV"
		accountIdKey := "ACCOUNT_ID"
		accountIdValue := account.AccountId
		accountTypeKey := "ACCOUNT_TYPE"
		accountTypeValue := account.AccountType
		organizationIdKey := "ORG_ID"
		organizationIdValue := models.LegacyOrganizationId(nodeTenant)
		userIdKey := "USER_ID"
		userIdValue := userId
		actionKey := "ACTION"
		actionValue := "CREATE"
		tableKey := "COMPUTE_NODES_TABLE"
		tableValue := os.Getenv("COMPUTE_NODES_TABLE")
		nodeNameKey := "NODE_NAME"
		nodeDescriptionKey := "NODE_DESCRIPTION"
		nameValue := req.Name
		descriptionValue := req.Description
		wmTagKey := "WM_TAG"
		wmTagValue := req.ProvisionerImageTag
		wmCpuKey := "WM_CPU"
		wmCpuValue := "1024" // Default CPU for workflow manager
		wmMemoryKey := "WM_MEMORY"
		wmMemoryValue := "2048" // Default memory for workflow manager
		provisionerImageKey := "PROVISIONER_IMAGE"
		provisionerImageValue := req.ProvisionerImage
		provisionerImageTagKey := "PROVISIONER_IMAGE_TAG"
		provisionerImageTagValue := req.ProvisionerImageTag
		deploymentModeKey := "DEPLOYMENT_MODE"
		deploymentModeValue := req.DeploymentMode
		runDataStoreKey := "RUN_DATA_STORE"
		runDataStoreValue := newNodeRunDataStore
		enableLLMAccessKey := "ENABLE_LLM_ACCESS"
		enableLLMAccessValue := "false"
		if req.EnableLLMAccess {
			enableLLMAccessValue = "true"
		}
		maxGpuInstancesKey := "MAX_GPU_INSTANCES"
		maxGpuInstancesValue := strconv.Itoa(resolveIntPtr(req.MaxGpuInstances, defaultMaxGpuInstances))
		gpuTierKey := "GPU_TIER"
		gpuTierValue := resolveStringPtr(req.GpuTier, "small")

		// Interactive (Jupyter) sessions. MaxInteractiveSessions>0 enables the
		// feature on the node; ENABLE_INTERACTIVE drives shared-infra ALB + DNS.
		// ACCOUNT_KEY is left unset so the provisioner defaults it to the AWS
		// account id (DNS-safe label for {accountKey}.compute.pennsieve.net).
		maxInteractiveSessionsValue := resolveIntPtr(req.MaxInteractiveSessions, 0)
		maxInteractiveSessionsKey := "MAX_INTERACTIVE_SESSIONS"
		maxInteractiveSessionsStr := strconv.Itoa(maxInteractiveSessionsValue)
		enableInteractiveKey := "ENABLE_INTERACTIVE"
		enableInteractiveValue := "false"
		if maxInteractiveSessionsValue > 0 {
			enableInteractiveValue = "true"
		}

		roleNameKey := "ROLE_NAME"
		roleNameValue := account.RoleName
		provisionerJobIdKey := "PROVISIONER_JOB_ID"
		provisionerJobIdValue := pendingNode.ProvisionerJobId
		externalIdKey := "EXTERNAL_ID"
		externalIdValue := account.ExternalId
		computeNodeIdKey := "COMPUTE_NODE_ID"
		computeNodeIdValue := nodeUuid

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
								Name:  &envKey,
								Value: &envValue,
							},
							{
								Name:  &nodeNameKey,
								Value: &nameValue,
							},
							{
								Name:  &nodeDescriptionKey,
								Value: &descriptionValue,
							},
							{
								Name:  &accountIdKey,
								Value: &accountIdValue,
							},
							{
								Name:  &accountTypeKey,
								Value: &accountTypeValue,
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
								Name:  &computeNodeIdKey,
								Value: &computeNodeIdValue,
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
								Name:  &maxGpuInstancesKey,
								Value: &maxGpuInstancesValue,
							},
							{
								Name:  &gpuTierKey,
								Value: &gpuTierValue,
							},
							{
								Name:  &runDataStoreKey,
								Value: &runDataStoreValue,
							},
							{
								Name:  &maxInteractiveSessionsKey,
								Value: &maxInteractiveSessionsStr,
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

		runTaskIn.Overrides.ContainerOverrides[0].Environment = append(runTaskIn.Overrides.ContainerOverrides[0].Environment,
			nodeRegionEnv(req.Region)...)
		taskRunner := runner.NewECSTaskRunner(client, runTaskIn)
		if err := taskRunner.Run(ctx); err != nil {
			log.Println(err)
			// No create is running: the node can be deleted.
			if nodeStore != nil {
				abandonProvisionerJob(ctx, nodeStore, &pendingNode, pendingNode.Status)
			}
			return events.APIGatewayV2HTTPResponse{
				StatusCode: 500,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrRunningFargateTask),
			}, nil
		}
	} else {
		log.Println("Skipping ECS task creation in test environment")
	}

	// Set up initial permissions for the node
	// Default to private visibility (only owner can access)
	nodeAccessTable := os.Getenv("NODE_ACCESS_TABLE")
	if nodeAccessTable != "" {
		nodeAccessStore := store_dynamodb.NewNodeAccessDatabaseStore(dynamoDBClient, nodeAccessTable)
		permissionService := service.NewPermissionService(nodeAccessStore, nil) // No PostgreSQL in Lambda for now

		// Set initial permissions - private by default
		permissionReq := models.NodeAccessRequest{
			NodeUuid:    nodeUuid,
			AccessScope: models.AccessScopePrivate,
		}

		err = permissionService.SetNodePermissions(ctx, nodeUuid, permissionReq, userId, organizationId, userId)
		if err != nil {
			log.Printf("Warning: Failed to set initial permissions for node %s: %v", nodeUuid, err)
			// Don't fail the request, but log the error
		}
	}

	// In test environment, return the created node details
	if envValue == "DOCKER" || envValue == "TEST" {
		responseOrganizationId := organizationId

		createdNode := models.Node{
			Uuid:        nodeUuid,
			Name:        req.Name,
			Description: req.Description,
			Account: models.NodeAccount{
				Uuid:        account.Uuid,
				AccountId:   account.AccountId,
				AccountType: account.AccountType,
			},
			OrganizationId:         responseOrganizationId,
			OwnerId:                userId,
			WorkflowManagerTag:     req.ProvisionerImageTag,
			ProvisionerImage:       req.ProvisionerImage,
			ProvisionerImageTag:    req.ProvisionerImageTag,
			DeploymentMode:         req.DeploymentMode,
			EnableLLMAccess:        req.EnableLLMAccess,
			LlmBaaAcknowledged:     req.LlmBaaAcknowledged,
			MaxGpuInstances:        resolveIntPtr(req.MaxGpuInstances, defaultMaxGpuInstances),
			GpuTier:                resolveStringPtr(req.GpuTier, "small"),
			MaxInteractiveSessions: resolveIntPtr(req.MaxInteractiveSessions, 0),
			Status:                 "Pending",
			Region:                 req.Region,
		}

		m, err := json.Marshal(createdNode)
		if err != nil {
			log.Println(err.Error())
			return events.APIGatewayV2HTTPResponse{
				StatusCode: 500,
				Body:       errors.ComputeHandlerError(handlerName, errors.ErrMarshaling),
			}, nil
		}

		return events.APIGatewayV2HTTPResponse{
			StatusCode: http.StatusCreated,
			Body:       string(m),
		}, nil
	}

	// Production environment - return simple message
	m, err := json.Marshal(models.NodeResponse{
		Message: "Compute node creation initiated",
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

// defaultMaxGpuInstances is a new node's GPU capacity when the request
// doesn't say: none. GPUs are something a node asks for; with the old default
// of 2, a node created through the API got GPU instances and, on a compliant
// node, the account's network got GPU endpoints nobody asked for.
const defaultMaxGpuInstances = 0

// resolveIntPtr returns the dereferenced pointer value, or the default if nil.
func resolveIntPtr(p *int, defaultVal int) int {
	if p != nil {
		return *p
	}
	return defaultVal
}

// resolveStringPtr returns the dereferenced pointer value, or the default if nil.
func resolveStringPtr(p *string, defaultVal string) string {
	if p != nil {
		return *p
	}
	return defaultVal
}
