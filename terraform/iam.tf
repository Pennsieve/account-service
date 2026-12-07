resource "aws_iam_role" "service_lambda_role" {
  name = "${var.environment_name}-${var.service_name}-lambda-role-${data.terraform_remote_state.region.outputs.aws_region_shortname}"

  assume_role_policy = <<EOF
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Action": "sts:AssumeRole",
      "Principal": {
        "Service": "lambda.amazonaws.com"
      },
      "Effect": "Allow",
      "Sid": ""
    }
  ]
}
EOF
}

resource "aws_iam_role_policy_attachment" "service_lambda_iam_policy_attachment" {
  role       = aws_iam_role.service_lambda_role.name
  policy_arn = aws_iam_policy.service_lambda_iam_policy.arn
}

resource "aws_iam_policy" "service_lambda_iam_policy" {
  name   = "${var.environment_name}-${var.service_name}-lambda-iam-policy-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  path   = "/"
  policy = data.aws_iam_policy_document.service_iam_policy_document.json
}

data "aws_iam_policy_document" "service_iam_policy_document" {

  statement {
    sid    = "AccountServiceLambdaLogsPermissions"
    effect = "Allow"
    actions = [
      "logs:CreateLogGroup",
      "logs:CreateLogStream",
      "logs:PutDestination",
      "logs:PutLogEvents",
      "logs:DescribeLogStreams"
    ]
    resources = ["*"]
  }

  statement {
    sid    = "AccountServiceLambdaRDSPermissions"
    effect = "Allow"
    actions = [
      "rds-db:connect"
    ]
    resources = [
      "*"
    ]
  }

  statement {
    sid    = "AccountServiceLambdaEC2Permissions"
    effect = "Allow"
    actions = [
      "ec2:CreateNetworkInterface",
      "ec2:DescribeNetworkInterfaces",
      "ec2:DeleteNetworkInterface",
      "ec2:AssignPrivateIpAddresses",
      "ec2:UnassignPrivateIpAddresses"
    ]
    resources = ["*"]
  }

  // Interactive-session signing keypair: account-service generates it on first
  // GET /interactive/jwks and reads it to serve the public JWKS.
  statement {
    sid    = "AccountServiceInteractiveSigningSecret"
    effect = "Allow"
    actions = [
      "secretsmanager:GetSecretValue",
      "secretsmanager:CreateSecret",
      "secretsmanager:PutSecretValue",
      "secretsmanager:DescribeSecret",
      "secretsmanager:TagResource"
    ]
    resources = [
      "arn:aws:secretsmanager:*:*:secret:${var.environment_name}-interactive-session-signing-*"
    ]
  }

  // Docker Hub credentials (shared with the ECS provisioner): the service Lambda
  // reads these to query the private provisioner repo for the latest released
  // image tag, used to flag outdated compute nodes on GET /compute-nodes.
  statement {
    sid    = "AccountServiceDockerHubCredentials"
    effect = "Allow"
    actions = [
      "secretsmanager:GetSecretValue",
    ]
    resources = [
      data.terraform_remote_state.platform_infrastructure.outputs.docker_hub_credentials_arn,
    ]
  }

  statement {
    sid    = "LambdaAccessToDynamoDB"
    effect = "Allow"

    actions = [
      "dynamodb:BatchGetItem",
      "dynamodb:GetItem",
      "dynamodb:Query",
      "dynamodb:Scan",
      "dynamodb:BatchWriteItem",
      "dynamodb:PutItem",
      "dynamodb:UpdateItem",
      "dynamodb:DeleteItem"
    ]

    resources = [
      aws_dynamodb_table.accounts_table.arn,
      "${aws_dynamodb_table.accounts_table.arn}/*",
      aws_dynamodb_table.account_workspace_table.arn,
      "${aws_dynamodb_table.account_workspace_table.arn}/*",
      aws_dynamodb_table.compute_resource_nodes_table.arn,
      "${aws_dynamodb_table.compute_resource_nodes_table.arn}/*",
      aws_dynamodb_table.compute_node_access_table.arn,
      "${aws_dynamodb_table.compute_node_access_table.arn}/*",
      aws_dynamodb_table.storage_nodes_table.arn,
      "${aws_dynamodb_table.storage_nodes_table.arn}/*",
      aws_dynamodb_table.storage_node_workspace_table.arn,
      "${aws_dynamodb_table.storage_node_workspace_table.arn}/*",
      aws_dynamodb_table.chat_user_quota_table.arn,
      "${aws_dynamodb_table.chat_user_quota_table.arn}/*",
      aws_dynamodb_table.chat_user_usage_table.arn,
      "${aws_dynamodb_table.chat_user_usage_table.arn}/*",
      aws_dynamodb_table.node_quota_table.arn,
      "${aws_dynamodb_table.node_quota_table.arn}/*",
      aws_dynamodb_table.storage_node_quota_table.arn,
      "${aws_dynamodb_table.storage_node_quota_table.arn}/*",
      aws_dynamodb_table.compute_role_codes_table.arn,
      "${aws_dynamodb_table.compute_role_codes_table.arn}/*"
    ]

  }

  statement {
    sid    = "StoragePolicyManagement"
    effect = "Allow"
    actions = [
      "iam:CreatePolicyVersion",
      "iam:DeletePolicyVersion",
      "iam:GetPolicy",
      "iam:ListPolicyVersions"
    ]
    resources = [
      aws_iam_policy.storage_read.arn,
      aws_iam_policy.storage_write.arn
    ]
  }

  statement {
    sid    = "ECSTaskPermissions"
    effect = "Allow"
    actions = [
      "ecs:DescribeTasks",
      "ecs:RunTask",
      "ecs:ListTasks",
      "ecs:DescribeTaskDefinition",
      "ecs:RegisterTaskDefinition"
    ]
    resources = ["*"]
  }

  statement {
    sid    = "ECSPassRole"
    effect = "Allow"
    actions = [
      "iam:PassRole",
    ]
    resources = ["*"]
  }

  statement {
    sid    = "SSMGetParameterPermissions"
    effect = "Allow"
    actions = [
      "ssm:GetParameter",
      "ssm:GetParameters",
      "ssm:GetParametersByPath"
    ]
    resources = ["arn:aws:ssm:${data.aws_region.current_region.name}:${data.aws_caller_identity.current.account_id}:parameter/${var.environment_name}/${var.service_name}/*"]
  }

  statement {
    sid       = "SSMKMSDecryptPermissions"
    effect    = "Allow"
    actions   = ["kms:Decrypt", "kms:GenerateDataKey*"]
    resources = [data.aws_kms_key.aws_ssm_kms_key.arn]
  }

  statement {
    sid    = "ECRAppStorePermissions"
    effect = "Allow"
    actions = [
      "ecr:SetRepositoryPolicy",
      "ecr:GetRepositoryPolicy"
    ]
    resources = [data.terraform_remote_state.platform_infrastructure.outputs.appstore_private_ecr_repository_arn]
  }

  statement {
    sid    = "InvokeDirectAuthorizerLambda"
    effect = "Allow"
    actions = [
      "lambda:InvokeFunction"
    ]
    resources = [
      data.terraform_remote_state.api_gateway.outputs.direct_authorizer_lambda_arn
    ]
  }

  statement {
    sid    = "InvokeComputeGatewayUrl"
    effect = "Allow"
    actions = [
      "lambda:InvokeFunctionUrl",
      # Both actions: a Function URL invoked from another AWS Organization
      # needs lambda:InvokeFunction as well (docs: urls-auth). Same-org
      # callers get by on InvokeFunctionUrl alone, which hid this for every
      # node in the platform's org while nodes in the SPARC org and in
      # customers' own orgs returned 403 at the URL edge.
      "lambda:InvokeFunction"
    ]
    resources = ["arn:aws:lambda:*:*:function:compute-gateway-*"]
  }

  # Assume the compute node's in-account role so gateway calls (secrets,
  # allowed-processors) are signed as an in-account principal.
  statement {
    sid    = "AllowAssumeComputeRole"
    effect = "Allow"
    actions = [
      "sts:AssumeRole",
    ]
    resources = [
      "arn:aws:iam::*:role/Pennsieve-Compute-*",
      "arn:aws:iam::*:role/ROLE-*",
    ]
  }

}


# Health Checker Lambda IAM Role
resource "aws_iam_role" "health_checker_lambda_role" {
  name = "${var.environment_name}-${var.service_name}-health-checker-lambda-role-${data.terraform_remote_state.region.outputs.aws_region_shortname}"

  assume_role_policy = <<EOF
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Action": "sts:AssumeRole",
      "Principal": {
        "Service": "lambda.amazonaws.com"
      },
      "Effect": "Allow",
      "Sid": ""
    }
  ]
}
EOF
}

resource "aws_iam_role_policy_attachment" "health_checker_lambda_iam_policy_attachment" {
  role       = aws_iam_role.health_checker_lambda_role.name
  policy_arn = aws_iam_policy.health_checker_lambda_iam_policy.arn
}

resource "aws_iam_policy" "health_checker_lambda_iam_policy" {
  name   = "${var.environment_name}-${var.service_name}-health-checker-lambda-iam-policy-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  path   = "/"
  policy = data.aws_iam_policy_document.health_checker_iam_policy_document.json
}

data "aws_iam_policy_document" "health_checker_iam_policy_document" {

  statement {
    sid    = "HealthCheckerLambdaLogsPermissions"
    effect = "Allow"
    actions = [
      "logs:CreateLogGroup",
      "logs:CreateLogStream",
      "logs:PutLogEvents"
    ]
    resources = ["*"]
  }

  statement {
    sid    = "HealthCheckerLambdaEC2Permissions"
    effect = "Allow"
    actions = [
      "ec2:CreateNetworkInterface",
      "ec2:DescribeNetworkInterfaces",
      "ec2:DeleteNetworkInterface",
      "ec2:AssignPrivateIpAddresses",
      "ec2:UnassignPrivateIpAddresses"
    ]
    resources = ["*"]
  }

  statement {
    sid    = "HealthCheckerNodesTablePermissions"
    effect = "Allow"

    actions = [
      "dynamodb:Scan",
      "dynamodb:GetItem",
      "dynamodb:UpdateItem"
    ]

    resources = [
      aws_dynamodb_table.compute_resource_nodes_table.arn,
      "${aws_dynamodb_table.compute_resource_nodes_table.arn}/*"
    ]
  }

  statement {
    sid    = "HealthCheckerLogTablePermissions"
    effect = "Allow"

    actions = [
      "dynamodb:PutItem"
    ]

    resources = [
      aws_dynamodb_table.health_check_log_table.arn,
      "${aws_dynamodb_table.health_check_log_table.arn}/*"
    ]
  }

  statement {
    sid    = "HealthCheckerInvokeComputeGatewayUrl"
    effect = "Allow"
    actions = [
      "lambda:InvokeFunctionUrl",
      # Both actions: a Function URL invoked from another AWS Organization
      # needs lambda:InvokeFunction as well (docs: urls-auth). Same-org
      # callers get by on InvokeFunctionUrl alone, which hid this for every
      # node in the platform's org while nodes in the SPARC org and in
      # customers' own orgs returned 403 at the URL edge.
      "lambda:InvokeFunction"
    ]
    resources = ["arn:aws:lambda:*:*:function:compute-gateway-*"]
  }

  // Reads the provisioner whitelist and writes the shared latest-tag cache that
  // GET /compute-nodes reads to flag outdated nodes.
  statement {
    sid    = "HealthCheckerProvisionerTagCache"
    effect = "Allow"
    actions = [
      "ssm:GetParameter",
      "ssm:PutParameter"
    ]
    resources = ["arn:aws:ssm:${data.aws_region.current_region.name}:${data.aws_caller_identity.current.account_id}:parameter/${var.environment_name}/${var.service_name}/*"]
  }

  // Docker Hub credentials (shared with the ECS provisioner) for querying the
  // private provisioner repo's tags.
  statement {
    sid    = "HealthCheckerDockerHubCredentials"
    effect = "Allow"
    actions = [
      "secretsmanager:GetSecretValue"
    ]
    resources = [
      data.terraform_remote_state.platform_infrastructure.outputs.docker_hub_credentials_arn
    ]
  }

}

# PROVISIONER RUNNER FARGATE TASK
resource "aws_iam_role" "provisioner_fargate_task_iam_role" {
  name = "${var.environment_name}-${var.service_name}-provisioner-task-role-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  path = "/service-roles/"

  assume_role_policy = <<EOF
{
    "Version": "2012-10-17",
    "Statement": [
    {
        "Action": "sts:AssumeRole",
        "Effect": "Allow",
        "Principal": {
        "Service": "ecs-tasks.amazonaws.com"
        }
    }
    ]
}
EOF

}

resource "aws_iam_role_policy_attachment" "provisioner_fargate_iam_role_policy_attachment" {
  role       = aws_iam_role.provisioner_fargate_task_iam_role.id
  policy_arn = aws_iam_policy.provisioner_iam_policy.arn
}

resource "aws_iam_policy" "provisioner_iam_policy" {
  name   = "${var.environment_name}-${var.service_name}-policy-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  policy = data.aws_iam_policy_document.provisioner_fargate_iam_policy_document.json
}

data "aws_iam_policy_document" "provisioner_fargate_iam_policy_document" {
  statement {
    sid    = "TaskSecretsManagerPermissions"
    effect = "Allow"

    actions = [
      "kms:Decrypt",
      "secretsmanager:GetSecretValue",
    ]

    resources = [
      data.terraform_remote_state.platform_infrastructure.outputs.docker_hub_credentials_arn,
      data.aws_kms_key.ssm_kms_key.arn,
    ]
  }

  statement {
    sid    = "AllowEventBridgePutEvents"
    effect = "Allow"

    actions = [
      "events:PutEvents"
    ]

    resources = ["*"]
  }

  statement {
    sid    = "TaskS3Permissions"
    effect = "Allow"
    actions = [
      "s3:List*",
    ]
    resources = [
      "*",
    ]
  }

  statement {
    effect = "Allow"

    actions = [
      "s3:*",
    ]

    resources = [
      data.terraform_remote_state.platform_infrastructure.outputs.discover_publish50_bucket_arn,
      "${data.terraform_remote_state.platform_infrastructure.outputs.discover_publish50_bucket_arn}/*",
    ]
  }
  statement {
    sid    = "TaskLogPermissions"
    effect = "Allow"
    actions = [
      "logs:CreateLogGroup",
      "logs:CreateLogStream",
      "logs:PutDestination",
      "logs:PutLogEvents",
      "logs:DescribeLogStreams"
    ]
    resources = ["*"]
  }

  statement {
    effect = "Allow"

    actions = [
      "iam:PutRolePolicy",
      "iam:GetRolePolicy",
    ]

    resources = ["*"]
  }

  statement {
    sid    = "AllowAssumeComputeRole"
    effect = "Allow"

    actions = [
      "sts:AssumeRole",
    ]

    resources = [
      "arn:aws:iam::*:role/Pennsieve-Compute-*",
    ]
  }

  # Read the interactive-session NS delegation from the Pennsieve parent hosted
  # zone. The provisioner gates phase 2 (ACM validation + HTTPS listener) on the
  # per-account zone being delegated; it must read that delegation
  # AUTHORITATIVELY via the Route53 API rather than a DNS lookup, because the
  # provisioner's VPC attaches a private pennsieve.net zone that shadows
  # compute.pennsieve.net (net.LookupNS there returns NXDOMAIN even when the
  # public delegation is live). ListHostedZonesByName has no resource-level
  # support, so it must be "*"; the record read is scoped to the parent zone.
  statement {
    sid       = "ProvisionerInteractiveDNSDelegationRead"
    effect    = "Allow"
    actions   = ["route53:ListHostedZonesByName"]
    resources = ["*"]
  }

  statement {
    sid     = "ProvisionerInteractiveDNSDelegationRecordRead"
    effect  = "Allow"
    actions = ["route53:ListResourceRecordSets"]
    resources = [
      try(aws_route53_zone.interactive_parent[0].arn, "arn:aws:route53:::hostedzone/none"),
    ]
  }

}

# EventBridge Handler Lambda IAM Role
resource "aws_iam_role" "eventbridge_handler_lambda_role" {
  name = "${var.environment_name}-${var.service_name}-eventbridge-lambda-role-${data.terraform_remote_state.region.outputs.aws_region_shortname}"

  assume_role_policy = <<EOF
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Action": "sts:AssumeRole",
      "Principal": {
        "Service": "lambda.amazonaws.com"
      },
      "Effect": "Allow",
      "Sid": ""
    }
  ]
}
EOF
}

resource "aws_iam_role_policy_attachment" "eventbridge_handler_lambda_iam_policy_attachment" {
  role       = aws_iam_role.eventbridge_handler_lambda_role.name
  policy_arn = aws_iam_policy.eventbridge_handler_lambda_iam_policy.arn
}

resource "aws_iam_policy" "eventbridge_handler_lambda_iam_policy" {
  name   = "${var.environment_name}-${var.service_name}-eventbridge-lambda-iam-policy-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  path   = "/"
  policy = data.aws_iam_policy_document.eventbridge_handler_iam_policy_document.json
}

data "aws_iam_policy_document" "eventbridge_handler_iam_policy_document" {

  statement {
    sid    = "EventBridgeHandlerLambdaLogsPermissions"
    effect = "Allow"
    actions = [
      "logs:CreateLogGroup",
      "logs:CreateLogStream",
      "logs:PutLogEvents"
    ]
    resources = ["*"]
  }

  statement {
    sid    = "EventBridgeHandlerLambdaEC2Permissions"
    effect = "Allow"
    actions = [
      "ec2:CreateNetworkInterface",
      "ec2:DescribeNetworkInterfaces",
      "ec2:DeleteNetworkInterface",
      "ec2:AssignPrivateIpAddresses",
      "ec2:UnassignPrivateIpAddresses"
    ]
    resources = ["*"]
  }

  statement {
    sid    = "EventBridgeHandlerDynamoDBPermissions"
    effect = "Allow"

    actions = [
      "dynamodb:GetItem",
      "dynamodb:PutItem",
      "dynamodb:UpdateItem",
      "dynamodb:DeleteItem",
      "dynamodb:Query",
      "dynamodb:Scan"
    ]

    resources = [
      aws_dynamodb_table.compute_resource_nodes_table.arn,
      "${aws_dynamodb_table.compute_resource_nodes_table.arn}/*",
      # The interactive phase-2 auto-trigger reads the accounts table to resolve
      # the per-account compute role before re-provisioning (reprovision_phase2.go).
      aws_dynamodb_table.accounts_table.arn,
      "${aws_dynamodb_table.accounts_table.arn}/*",
      aws_dynamodb_table.storage_nodes_table.arn,
      "${aws_dynamodb_table.storage_nodes_table.arn}/*",
      aws_dynamodb_table.storage_node_workspace_table.arn,
      "${aws_dynamodb_table.storage_node_workspace_table.arn}/*"
    ]
  }

  statement {
    sid    = "EventBridgeHandlerStoragePolicyManagement"
    effect = "Allow"
    actions = [
      "iam:CreatePolicyVersion",
      "iam:DeletePolicyVersion",
      "iam:GetPolicy",
      "iam:ListPolicyVersions"
    ]
    resources = [
      aws_iam_policy.storage_read.arn,
      aws_iam_policy.storage_write.arn
    ]
  }

  # Upsert/remove the NS delegation record for interactive-session subdomains in
  # the Pennsieve parent hosted zone. Scoped to the configured parent zone only.
  statement {
    sid    = "EventBridgeHandlerInteractiveDNSDelegation"
    effect = "Allow"
    actions = [
      "route53:ChangeResourceRecordSets",
      "route53:ListResourceRecordSets",
      "route53:GetChange"
    ]
    resources = [
      try(aws_route53_zone.interactive_parent[0].arn, "arn:aws:route53:::hostedzone/none"),
      "arn:aws:route53:::change/*"
    ]
  }

  # Auto-trigger interactive phase 2: after creating the NS delegation, the
  # handler launches an UPDATE re-provision so the provisioner completes ACM
  # validation + the HTTPS listener (which it skipped on the first pass to avoid
  # deadlocking on an undelegated zone). Mirrors the service lambda's ECS perms.
  statement {
    sid    = "EventBridgeHandlerReprovision"
    effect = "Allow"
    actions = [
      "ecs:RunTask",
      "ecs:DescribeTaskDefinition",
      "ecs:RegisterTaskDefinition"
    ]
    resources = ["*"]
  }

  statement {
    sid       = "EventBridgeHandlerPassRole"
    effect    = "Allow"
    actions   = ["iam:PassRole"]
    resources = ["*"]
  }

  # Phase 2 resolves a node's floating provisioner tag at or below the
  # operator-set maximum release: it reads that parameter and the shared
  # latest-tag cache (read only; String parameters, no KMS).
  statement {
    sid     = "EventBridgeHandlerProvisionerReleaseParams"
    effect  = "Allow"
    actions = ["ssm:GetParameter"]
    resources = concat(
      [aws_ssm_parameter.provisioner_max_release.arn],
      [for p in aws_ssm_parameter.provisioner_latest_tag : p.arn],
    )
  }

}




# IAM role for the check access Lambda function
resource "aws_iam_role" "check_access_lambda_role" {
  name = "${var.environment_name}-${var.service_name}-check-access-lambda-role"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Action = "sts:AssumeRole"
        Effect = "Allow"
        Principal = {
          Service = "lambda.amazonaws.com"
        }
      }
    ]
  })
}

# Attach basic Lambda execution policy
resource "aws_iam_role_policy_attachment" "check_access_lambda_basic" {
  role       = aws_iam_role.check_access_lambda_role.name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AWSLambdaVPCAccessExecutionRole"
}

# Policy for DynamoDB access
resource "aws_iam_role_policy" "check_access_lambda_dynamodb" {
  name = "${var.environment_name}-${var.service_name}-check-access-dynamodb-policy"
  role = aws_iam_role.check_access_lambda_role.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect = "Allow"
        Action = [
          "dynamodb:GetItem",
          "dynamodb:Query",
          "dynamodb:Scan",
          "dynamodb:BatchGetItem"
        ]
        Resource = [
          aws_dynamodb_table.compute_node_access_table.arn,
          "${aws_dynamodb_table.compute_node_access_table.arn}/*"
        ]
      }
    ]
  })
}

# Policy for invoking the direct authorizer Lambda
resource "aws_iam_role_policy" "check_access_lambda_authorizer" {
  name = "${var.environment_name}-${var.service_name}-check-access-authorizer-policy"
  role = aws_iam_role.check_access_lambda_role.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect = "Allow"
        Action = [
          "lambda:InvokeFunction"
        ]
        Resource = [
          data.terraform_remote_state.api_gateway.outputs.direct_authorizer_lambda_arn
        ]
      }
    ]
  })
}

# Policy for RDS Proxy access via IAM authentication
resource "aws_iam_role_policy" "check_access_lambda_rds" {
  name = "${var.environment_name}-${var.service_name}-check-access-rds-policy"
  role = aws_iam_role.check_access_lambda_role.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect = "Allow"
        Action = [
          "rds-db:connect"
        ]
        Resource = [
          "*"
        ]
      }
    ]
  })
}

# Managed IAM Policies for storage bucket access
# These policies are dynamically updated by Lambda when storage nodes are created/modified/deleted
resource "aws_iam_policy" "storage_read" {
  name = "${var.environment_name}-storage-bucket-read"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid      = "StorageBucketRead"
      Effect   = "Allow"
      Action   = ["s3:GetObject", "s3:GetObjectVersion", "s3:GetObjectAttributes", "s3:ListBucket", "s3:ListBucketVersions", "s3:GetObjectTagging"]
      Resource = ["arn:aws:s3:::placeholder"]
    }]
  })

  lifecycle {
    ignore_changes = [policy]
  }

  tags = merge(
    local.common_tags,
    {
      "Name"         = "${var.environment_name}-storage-bucket-read"
      "service_name" = var.service_name
    },
  )
}

resource "aws_iam_policy" "storage_write" {
  name = "${var.environment_name}-storage-bucket-write"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid      = "StorageBucketWrite"
      Effect   = "Allow"
      Action   = ["s3:PutObject", "s3:DeleteObject", "s3:DeleteObjectVersion", "s3:PutObjectTagging", "s3:AbortMultipartUpload"]
      Resource = ["arn:aws:s3:::placeholder"]
    }]
  })

  lifecycle {
    ignore_changes = [policy]
  }

  tags = merge(
    local.common_tags,
    {
      "Name"         = "${var.environment_name}-storage-bucket-write"
      "service_name" = var.service_name
    },
  )
}

# Bucket configuration reads, for consumers that report on a storage bucket
# without needing a byte of what is in it (the infra dashboard's Fleet screen
# is the first). Deliberately separate from the read policy: reporting on a
# bucket must not imply access to research data. Bucket-level ARNs only —
# these operations take no object ARN. Regenerated by the same Lambda as the
# read and write policies whenever storage nodes change.
resource "aws_iam_policy" "storage_metadata" {
  name = "${var.environment_name}-storage-bucket-metadata"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid      = "StorageBucketMetadata"
      Effect   = "Allow"
      Action   = ["s3:GetBucketLocation", "s3:GetEncryptionConfiguration", "s3:GetBucketVersioning", "s3:GetBucketPublicAccessBlock", "s3:GetBucketPolicyStatus", "s3:GetBucketTagging"]
      Resource = ["arn:aws:s3:::placeholder"]
    }]
  })

  lifecycle {
    ignore_changes = [policy]
  }

  tags = merge(
    local.common_tags,
    {
      "Name"         = "${var.environment_name}-storage-bucket-metadata"
      "service_name" = var.service_name
    },
  )
}