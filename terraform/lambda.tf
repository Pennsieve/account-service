resource "aws_lambda_function" "service_lambda" {
  description   = "Account Service (image_tag: ${var.image_tag})"
  function_name = "${var.environment_name}-${var.service_name}-service-lambda-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  handler       = "bootstrap"
  runtime       = "provided.al2023"
  architectures = ["arm64"]
  role          = aws_iam_role.service_lambda_role.arn
  timeout       = 300
  # Lambda's CPU scales with memory: at 128 MB (~1/14 vCPU) listing compute
  # nodes took 0.9-1.8 s. 1024 MB is ~8x the CPU at about the same cost per
  # request, since billing is memory x duration.
  memory_size = 1024
  s3_bucket   = var.lambda_bucket
  s3_key      = "${var.service_name}/${var.service_name}-${var.image_tag}.zip"

  tags = merge(local.common_tags, { ImageTag = var.image_tag })

  vpc_config {
    subnet_ids         = tolist(data.terraform_remote_state.vpc.outputs.private_subnet_ids)
    security_group_ids = [data.terraform_remote_state.platform_infrastructure.outputs.upload_v2_security_group_id]
  }

  environment {
    variables = {
      IMAGE_TAG               = var.image_tag
      ENV                     = var.environment_name
      PENNSIEVE_DOMAIN        = data.terraform_remote_state.account.outputs.domain_name,
      REGION                  = var.aws_region,
      ACCOUNTS_TABLE          = aws_dynamodb_table.accounts_table.name
      ACCOUNT_WORKSPACE_TABLE = aws_dynamodb_table.account_workspace_table.name
      COMPUTE_NODES_TABLE     = aws_dynamodb_table.compute_resource_nodes_table.name
      NODE_ACCESS_TABLE       = aws_dynamodb_table.compute_node_access_table.name
      CHAT_USER_QUOTA_TABLE   = aws_dynamodb_table.chat_user_quota_table.name
      CHAT_USER_USAGE_TABLE   = aws_dynamodb_table.chat_user_usage_table.name
      // The platform compute node, usable by everyone (variables.tf).
      PLATFORM_COMPUTE_NODE_UUID = var.platform_compute_node_uuid
      COMPUTE_NODE_REGIONS       = join(",", sort(keys(var.compute_node_regions)))

      // Pipeline spend limits per compute node. Unlike the LLM caps below,
      // these have no platform-wide default: pipeline compute runs in the node
      // owner's own AWS account, so an absent policy row means unlimited.
      // Capping is opt-in per node, which is what keeps customer-owned nodes
      // unaffected. workflow-service reads this table to gate run creation.
      NODE_QUOTA_TABLE = aws_dynamodb_table.node_quota_table.name

      // Download byte budgets per storage node. download-service reads this
      // table to refuse signed links over budget; an absent row inherits the
      // platform default it holds (500 GB/user/day, 3 TB/workspace/week).
      STORAGE_NODE_QUOTA_TABLE = aws_dynamodb_table.storage_node_quota_table.name

      // External IDs issued with role configurations, and to whom: only that
      // user can register the role with one (POST /accounts).
      ROLE_CODES_TABLE = aws_dynamodb_table.compute_role_codes_table.name

      // The compute role's CloudFormation template (cloudformation.tf): what
      // role setups point the app, the CLI and CloudShell at, and its version,
      // which accounts connected with an older one are compared against.
      CFN_TEMPLATE_URL     = local.cfn_template_url
      CFN_TEMPLATE_VERSION = tostring(local.cfn_template_version)
      // Platform safety cap for per-user chat & workflow LLM spend. MUST
      // mirror the values set on the chat-service Lambda — both services
      // resolve effective quotas the same way (user row → __default__ →
      // safety cap), so divergent values mean the "effective quota"
      // endpoint here disagrees with what chat-service actually enforces.
      // Owners can raise per-node by writing a __default__ row.
      DEFAULT_USER_DAILY_COST_USD   = var.default_user_daily_cost_usd
      DEFAULT_USER_MONTHLY_COST_USD = var.default_user_monthly_cost_usd
      DEFAULT_USER_PER_WORKFLOW_USD = var.default_user_per_workflow_usd
      DIRECT_AUTHORIZER_LAMBDA_NAME = data.terraform_remote_state.api_gateway.outputs.direct_authorizer_lambda_name
      # Interactive-session broker signing keypair (account-service owns it;
      # workflow-service reads the same secret to sign; sidecars verify via the
      # public JWKS at GET /interactive/jwks).
      INTERACTIVE_SIGNING_SECRET = "${var.environment_name}-interactive-session-signing"
      # PostgreSQL Configuration
      POSTGRES_HOST                  = data.terraform_remote_state.pennsieve_postgres.outputs.rds_proxy_endpoint
      POSTGRES_PORT                  = "5432"
      POSTGRES_USER                  = "${var.environment_name}_rds_proxy_user"
      POSTGRES_ORGANIZATION_DATABASE = "pennsieve_postgres"
      # ECS Configuration for compute node provisioning
      TASK_DEF_ARN                    = aws_ecs_task_definition.provisioner_ecs_task_definition.arn
      CLUSTER_ARN                     = data.terraform_remote_state.fargate.outputs.ecs_cluster_arn
      SUBNET_IDS                      = join(",", data.terraform_remote_state.vpc.outputs.private_subnet_ids)
      SECURITY_GROUP                  = data.terraform_remote_state.platform_infrastructure.outputs.rehydration_fargate_security_group_id
      TASK_DEF_CONTAINER_NAME         = var.tier
      APP_STORE_ECR_REPOSITORY        = data.terraform_remote_state.platform_infrastructure.outputs.appstore_private_ecr_repository_url
      STORAGE_NODES_TABLE             = aws_dynamodb_table.storage_nodes_table.name
      STORAGE_NODE_WORKSPACE_TABLE    = aws_dynamodb_table.storage_node_workspace_table.name
      STORAGE_READ_POLICY_ARN         = aws_iam_policy.storage_read.arn
      STORAGE_WRITE_POLICY_ARN        = aws_iam_policy.storage_write.arn
      STORAGE_METADATA_POLICY_ARN     = aws_iam_policy.storage_metadata.arn
      STORAGE_TASK_DEF_ARN            = aws_ecs_task_definition.storage_provisioner_task.arn
      STORAGE_TASK_DEF_CONTAINER_NAME = "storage-provisioner"
      # Docker Hub credentials (shared with the ECS provisioner) used to look up
      # the latest released provisioner image tag for the outdated-node hint.
      DOCKER_HUB_CREDENTIALS_SECRET_ARN = data.terraform_remote_state.platform_infrastructure.outputs.docker_hub_credentials_arn
      # Operator-set maximum provisioner release (change control).
      PROVISIONER_MAX_RELEASE_PARAM = aws_ssm_parameter.provisioner_max_release.name
    }
  }
}

# EventBridge Handler Lambda Function
resource "aws_lambda_function" "eventbridge_handler_lambda" {
  description   = "Account Service EventBridge Handler (image_tag: ${var.image_tag})"
  function_name = "${var.environment_name}-${var.service_name}-eventbridge-handler-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  handler       = "bootstrap"
  runtime       = "provided.al2023"
  architectures = ["arm64"]
  role          = aws_iam_role.eventbridge_handler_lambda_role.arn
  timeout       = 60
  memory_size   = 128
  s3_bucket     = var.lambda_bucket
  s3_key        = "${var.service_name}/${var.service_name}-eventbridge-handler-${var.image_tag}.zip"

  tags = merge(local.common_tags, { ImageTag = var.image_tag })

  vpc_config {
    subnet_ids         = tolist(data.terraform_remote_state.vpc.outputs.private_subnet_ids)
    security_group_ids = [data.terraform_remote_state.platform_infrastructure.outputs.upload_v2_security_group_id]
  }

  environment {
    variables = {
      IMAGE_TAG                    = var.image_tag
      ENV                          = var.environment_name
      REGION                       = var.aws_region
      COMPUTE_NODES_TABLE          = aws_dynamodb_table.compute_resource_nodes_table.name
      STORAGE_NODES_TABLE          = aws_dynamodb_table.storage_nodes_table.name
      STORAGE_NODE_WORKSPACE_TABLE = aws_dynamodb_table.storage_node_workspace_table.name
      STORAGE_READ_POLICY_ARN      = aws_iam_policy.storage_read.arn
      STORAGE_WRITE_POLICY_ARN     = aws_iam_policy.storage_write.arn
      STORAGE_METADATA_POLICY_ARN  = aws_iam_policy.storage_metadata.arn
      # Parent zone (compute.pennsieve.net) for interactive-session subdomain
      # NS delegation. Empty disables delegation (no-op).
      INTERACTIVE_PARENT_ZONE_ID = try(aws_route53_zone.interactive_parent[0].zone_id, "")
      INTERACTIVE_PARENT_DOMAIN  = var.interactive_parent_domain
      # Provisioner-launch config — the handler auto-triggers interactive phase 2
      # (UPDATE re-provision) after it creates the NS delegation. Mirrors the
      # service lambda. Empty/unset → the handler logs + skips (graceful).
      ACCOUNTS_TABLE          = aws_dynamodb_table.accounts_table.name
      TASK_DEF_ARN            = aws_ecs_task_definition.provisioner_ecs_task_definition.arn
      CLUSTER_ARN             = data.terraform_remote_state.fargate.outputs.ecs_cluster_arn
      SUBNET_IDS              = join(",", data.terraform_remote_state.vpc.outputs.private_subnet_ids)
      SECURITY_GROUP          = data.terraform_remote_state.platform_infrastructure.outputs.rehydration_fargate_security_group_id
      TASK_DEF_CONTAINER_NAME = var.tier
      # Phase 2 re-provisions with the node's stored tag; a floating one
      # resolves at or below this ceiling.
      PROVISIONER_MAX_RELEASE_PARAM = aws_ssm_parameter.provisioner_max_release.name
    }
  }
}

# EventBridge Rule for Compute Node Provisioning Events
resource "aws_cloudwatch_event_rule" "compute_node_provisioning" {
  name        = "${var.environment_name}-compute-node-provisioning-events"
  description = "Capture compute node provisioning events"

  event_pattern = jsonencode({
    source = ["compute-node-provisioner"]
    detail-type = [
      "ComputeNodeCREATE",
      "ComputeNodeCREATEError",
      "ComputeNodeUPDATE",
      "ComputeNodeUPDATEError",
      "ComputeNodeDELETE",
      "ComputeNodeDELETEError"
    ]
  })
}

# EventBridge Target - Lambda Function
resource "aws_cloudwatch_event_target" "lambda" {
  rule      = aws_cloudwatch_event_rule.compute_node_provisioning.name
  target_id = "ComputeNodeEventBridgeHandler"
  arn       = aws_lambda_function.eventbridge_handler_lambda.arn
}

# Lambda Permission for EventBridge to invoke the function
resource "aws_lambda_permission" "eventbridge" {
  statement_id  = "AllowExecutionFromEventBridge"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.eventbridge_handler_lambda.function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.compute_node_provisioning.arn
}

# EventBridge Rule for Storage Node Provisioning Events
resource "aws_cloudwatch_event_rule" "storage_node_provisioning" {
  name        = "${var.environment_name}-storage-node-provisioning-events"
  description = "Capture storage node provisioning events"

  event_pattern = jsonencode({
    source = ["storage-node-provisioner"]
    detail-type = [
      "StorageNodeCREATE",
      "StorageNodeCREATEError",
      "StorageNodeUPDATE",
      "StorageNodeUPDATEError",
      "StorageNodeDELETE",
      "StorageNodeDELETEError"
    ]
  })
}

# EventBridge Target - reuse the same eventbridge handler Lambda
resource "aws_cloudwatch_event_target" "storage_lambda" {
  rule      = aws_cloudwatch_event_rule.storage_node_provisioning.name
  target_id = "StorageNodeEventBridgeHandler"
  arn       = aws_lambda_function.eventbridge_handler_lambda.arn
}

# Lambda Permission for storage EventBridge to invoke the function
resource "aws_lambda_permission" "storage_eventbridge" {
  statement_id  = "AllowExecutionFromStorageEventBridge"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.eventbridge_handler_lambda.function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.storage_node_provisioning.arn
}

# Storage Node Provisioner Fargate Task Definition
resource "aws_ecs_task_definition" "storage_provisioner_task" {
  family                   = "${var.environment_name}-${var.service_name}-storage-provisioner-task-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.task_cpu
  memory                   = var.task_memory
  task_role_arn            = aws_iam_role.provisioner_fargate_task_iam_role.arn
  execution_role_arn       = aws_iam_role.provisioner_fargate_task_iam_role.arn

  container_definitions = jsonencode([{
    name      = "storage-provisioner"
    image     = "${var.storage_provisioner_image}:${var.storage_provisioner_image_tag}"
    essential = true
    cpu       = 0
    memory    = 2048
    environment = [
      { name = "ENV", value = var.environment_name },
      { name = "REGION", value = var.aws_region }
    ]
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        "awslogs-group"         = aws_cloudwatch_log_group.storage_provisioner_log_group.name
        "awslogs-region"        = data.aws_region.current_region.name
        "awslogs-stream-prefix" = "fargate"
      }
    }
    repositoryCredentials = {
      credentialsParameter = data.terraform_remote_state.platform_infrastructure.outputs.docker_hub_credentials_arn
    }
  }])
}

# CloudWatch Log Group for Storage Provisioner
resource "aws_cloudwatch_log_group" "storage_provisioner_log_group" {
  name              = "/aws/fargate/${var.environment_name}-${var.service_name}-storage-provisioner-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  retention_in_days = 30
  tags              = local.common_tags
}

# Lambda function for internal service-to-service access checking
# This function is NOT exposed through API Gateway and can only be invoked directly

# Lambda function for checking user access to compute nodes
resource "aws_lambda_function" "check_user_node_access" {
  description   = "Account Service check user node access (image_tag: ${var.image_tag})"
  function_name = "${var.environment_name}-${var.service_name}-check-access-lambda-use1"
  role          = aws_iam_role.check_access_lambda_role.arn

  s3_bucket = var.lambda_bucket
  s3_key    = "${var.service_name}/${var.service_name}-check-access-${var.image_tag}.zip"

  handler       = "bootstrap"
  runtime       = "provided.al2023"
  architectures = ["arm64"]
  timeout       = 30
  memory_size   = 256

  environment {
    variables = {
      IMAGE_TAG                     = var.image_tag
      ENV                           = var.environment_name
      NODE_ACCESS_TABLE             = aws_dynamodb_table.compute_node_access_table.name
      DIRECT_AUTHORIZER_LAMBDA_NAME = data.terraform_remote_state.api_gateway.outputs.direct_authorizer_lambda_name
      PLATFORM_COMPUTE_NODE_UUID    = var.platform_compute_node_uuid
      # PostgreSQL Configuration via RDS Proxy with IAM auth
      POSTGRES_HOST                  = data.terraform_remote_state.pennsieve_postgres.outputs.rds_proxy_endpoint
      POSTGRES_PORT                  = "5432"
      POSTGRES_USER                  = "${var.environment_name}_rds_proxy_user"
      POSTGRES_ORGANIZATION_DATABASE = "pennsieve_postgres"
    }
  }

  vpc_config {
    subnet_ids         = tolist(data.terraform_remote_state.vpc.outputs.private_subnet_ids)
    security_group_ids = [data.terraform_remote_state.platform_infrastructure.outputs.upload_v2_security_group_id]
  }

  tags = merge(
    local.common_tags,
    {
      ImageTag         = var.image_tag
      "lambda:purpose" = "internal-access-check"
      "lambda:trigger" = "direct-invocation"
    }
  )
}

# Lambda permission to allow any Lambda function in the same account to invoke this function.
# The principal is the account root ARN, not the bare account ID: AWS stores an
# account-ID principal as this ARN, and since principal forces replacement, the
# bare ID makes every plan destroy and recreate this permission.
resource "aws_lambda_permission" "allow_same_account_lambdas" {
  statement_id  = "AllowSameAccountLambdasInvoke"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.check_user_node_access.function_name
  principal     = "arn:aws:iam::${data.aws_caller_identity.current.account_id}:root"
}

# Health Checker Lambda Function
resource "aws_lambda_function" "health_checker_lambda" {
  description   = "Account Service Health Checker (image_tag: ${var.image_tag})"
  function_name = "${var.environment_name}-${var.service_name}-health-checker-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  handler       = "bootstrap"
  runtime       = "provided.al2023"
  architectures = ["arm64"]
  role          = aws_iam_role.health_checker_lambda_role.arn
  timeout       = 300
  memory_size   = 256
  s3_bucket     = var.lambda_bucket
  s3_key        = "${var.service_name}/${var.service_name}-health-checker-${var.image_tag}.zip"

  tags = merge(local.common_tags, { ImageTag = var.image_tag })

  vpc_config {
    subnet_ids         = tolist(data.terraform_remote_state.vpc.outputs.private_subnet_ids)
    security_group_ids = [data.terraform_remote_state.platform_infrastructure.outputs.upload_v2_security_group_id]
  }

  environment {
    variables = {
      IMAGE_TAG              = var.image_tag
      ENV                    = var.environment_name
      REGION                 = var.aws_region
      COMPUTE_NODES_TABLE    = aws_dynamodb_table.compute_resource_nodes_table.name
      HEALTH_CHECK_LOG_TABLE = aws_dynamodb_table.health_check_log_table.name
      # Docker Hub credentials (shared with the ECS provisioner): the health
      # checker refreshes the shared latest-provisioner-tag SSM cache each run.
      DOCKER_HUB_CREDENTIALS_SECRET_ARN = data.terraform_remote_state.platform_infrastructure.outputs.docker_hub_credentials_arn
    }
  }
}

# EventBridge Rule - run health checker every 30 minutes
resource "aws_cloudwatch_event_rule" "health_checker_schedule" {
  name                = "${var.environment_name}-compute-health-checker-schedule"
  description         = "Run compute node health checker every 30 minutes"
  schedule_expression = "rate(30 minutes)"
}

# EventBridge Target - Health Checker Lambda
resource "aws_cloudwatch_event_target" "health_checker_lambda" {
  rule      = aws_cloudwatch_event_rule.health_checker_schedule.name
  target_id = "ComputeHealthChecker"
  arn       = aws_lambda_function.health_checker_lambda.arn
}

# Lambda Permission for EventBridge to invoke the health checker
resource "aws_lambda_permission" "health_checker_eventbridge" {
  statement_id  = "AllowExecutionFromEventBridge"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.health_checker_lambda.function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.health_checker_schedule.arn
}