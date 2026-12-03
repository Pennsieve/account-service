resource "aws_dynamodb_table" "accounts_table" {
  name           = "${var.environment_name}-compute-resource-accounts-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "uuid"

  attribute {
    name = "uuid"
    type = "S"
  }
  
  attribute {
    name = "userId"
    type = "S"
  }
  
  global_secondary_index {
    name            = "userId-index"
    hash_key        = "userId"
    projection_type = "ALL"
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-compute-resource-accounts-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-compute-resource-accounts-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

resource "aws_dynamodb_table" "account_workspace_table" {
  name           = "${var.environment_name}-compute-resource-account-workspace-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "accountUuid"
  range_key      = "workspaceId"

  attribute {
    name = "accountUuid"
    type = "S"
  }
  
  attribute {
    name = "workspaceId"
    type = "S"
  }
  
  global_secondary_index {
    name            = "workspaceId-index"
    hash_key        = "workspaceId"
    projection_type = "ALL"
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-compute-resource-account-workspace-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-compute-resource-account-workspace-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

resource "aws_dynamodb_table" "compute_resource_nodes_table" {
  name           = "${var.environment_name}-compute-resource-nodes-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "uuid"

  attribute {
    name = "uuid"
    type = "S"
  }
  
  attribute {
    name = "organizationId"
    type = "S"
  }
  
  attribute {
    name = "userId"
    type = "S"
  }
  
  attribute {
    name = "accountUuid"
    type = "S"
  }
  
  global_secondary_index {
    name            = "organizationId-index"
    hash_key        = "organizationId"
    projection_type = "ALL"
  }
  
  global_secondary_index {
    name            = "accountUuid-index"
    hash_key        = "accountUuid"
    projection_type = "ALL"
  }
  
  global_secondary_index {
    name            = "userId-index"
    hash_key        = "userId"
    projection_type = "ALL"
  }
  
  ttl {
    attribute_name = "TimeToExist"
    enabled        = true
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-compute-resource-nodes-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-compute-resource-nodes-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

resource "aws_dynamodb_table" "health_check_log_table" {
  name           = "${var.environment_name}-compute-health-check-log-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "nodeId"
  range_key      = "timestamp"

  attribute {
    name = "nodeId"
    type = "S"
  }

  attribute {
    name = "timestamp"
    type = "S"
  }

  ttl {
    attribute_name = "ttl"
    enabled        = true
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-compute-health-check-log-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-compute-health-check-log-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

resource "aws_dynamodb_table" "storage_nodes_table" {
  name           = "${var.environment_name}-storage-nodes-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "uuid"

  attribute {
    name = "uuid"
    type = "S"
  }

  attribute {
    name = "accountUuid"
    type = "S"
  }

  global_secondary_index {
    name            = "accountUuid-index"
    hash_key        = "accountUuid"
    projection_type = "ALL"
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-storage-nodes-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-storage-nodes-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

resource "aws_dynamodb_table" "storage_node_workspace_table" {
  name           = "${var.environment_name}-storage-node-workspace-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "storageNodeUuid"
  range_key      = "workspaceId"

  attribute {
    name = "storageNodeUuid"
    type = "S"
  }

  attribute {
    name = "workspaceId"
    type = "S"
  }

  global_secondary_index {
    name            = "workspaceId-index"
    hash_key        = "workspaceId"
    projection_type = "ALL"
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-storage-node-workspace-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-storage-node-workspace-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

resource "aws_dynamodb_table" "chat_user_quota_table" {
  name           = "${var.environment_name}-chat-user-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "computeNodeId"
  range_key      = "userId"

  attribute {
    name = "computeNodeId"
    type = "S"
  }

  attribute {
    name = "userId"
    type = "S"
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-chat-user-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-chat-user-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

// Pipeline spend limits per compute node.
//
// Separate from chat_user_quota on purpose. That table is keyed
// (computeNodeId, userId) so every row is about a user, but a node-wide
// pipeline cap ("this node may spend $20/day across all users") is not
// per-user. Here the scope lives in the sort key instead:
//
//   pk = NODE#{nodeUuid}
//   sk = LIMITS#ALL | LIMITS#DEFAULT | LIMITS#USER#{userId}
//
// One begins_with query returns all three resolution tiers. No TTL: policy is
// durable until an operator changes it.
resource "aws_dynamodb_table" "node_quota_table" {
  name         = "${var.environment_name}-node-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "pk"
  range_key    = "sk"

  attribute {
    name = "pk"
    type = "S"
  }

  attribute {
    name = "sk"
    type = "S"
  }

  point_in_time_recovery {
    enabled = true
  }

  tags = merge(
    local.common_tags,
    {
      "Name"         = "${var.environment_name}-node-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
      "name"         = "${var.environment_name}-node-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
      "service_name" = var.service_name
    },
  )
}

// Download byte budgets per storage node.
//
// download-service reads this table directly when it signs download links and
// refuses links that would exceed the budget; account-service owns the rows and
// the API (/storage-nodes/{id}/download-quotas). Same layout as node_quota_table,
// with the workspace as the override tier:
//
//   pk = NODE#{storageNodeUuid}
//   sk = LIMITS#DEFAULT | LIMITS#WORKSPACE#{workspaceNodeId}
//
// Attributes: userDailyBytes (per user per UTC day), workspaceWeeklyBytes (per
// workspace per ISO week). An absent attribute inherits, workspace row -> default
// row -> download-service's platform default; 0 blocks downloads. No TTL:
// policy is durable until an operator changes it.
resource "aws_dynamodb_table" "storage_node_quota_table" {
  name         = "${var.environment_name}-storage-node-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "pk"
  range_key    = "sk"

  attribute {
    name = "pk"
    type = "S"
  }

  attribute {
    name = "sk"
    type = "S"
  }

  point_in_time_recovery {
    enabled = true
  }

  tags = merge(
    local.common_tags,
    {
      "Name"         = "${var.environment_name}-storage-node-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
      "name"         = "${var.environment_name}-storage-node-quota-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
      "service_name" = var.service_name
    },
  )
}

resource "aws_dynamodb_table" "chat_user_usage_table" {
  name           = "${var.environment_name}-chat-user-usage-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "userNodeDate"
  range_key      = "recordType"

  attribute {
    name = "userNodeDate"
    type = "S"
  }

  attribute {
    name = "recordType"
    type = "S"
  }

  ttl {
    attribute_name = "expiresAt"
    enabled        = true
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-chat-user-usage-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-chat-user-usage-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

resource "aws_dynamodb_table" "compute_node_access_table" {
  name           = "${var.environment_name}-compute-node-access-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode   = "PAY_PER_REQUEST"
  hash_key       = "entityId"
  range_key      = "nodeId"

  attribute {
    name = "entityId"
    type = "S"
  }
  
  attribute {
    name = "nodeId"
    type = "S"
  }
  
  attribute {
    name = "organizationId"
    type = "S"
  }
  
  # GSI for querying "who has access to this node"
  global_secondary_index {
    name            = "nodeId-entityId-index"
    hash_key        = "nodeId"
    range_key       = "entityId"
    projection_type = "ALL"
  }
  
  # GSI for querying workspace-wide accessible nodes
  global_secondary_index {
    name            = "organizationId-nodeId-index"
    hash_key        = "organizationId"
    range_key       = "nodeId"
    projection_type = "ALL"
  }

tags = merge(
  local.common_tags,
  {
    "Name"         = "${var.environment_name}-compute-node-access-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "name"         = "${var.environment_name}-compute-node-access-table-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
    "service_name" = var.service_name
  },
  )
}

// The external IDs Pennsieve issues with role configurations (GET
// /role-policy): to whom, for which role, until when, and whether a
// registration used it. POST /accounts accepts an external ID only as one of
// these, issued to the user registering, so a code seen in someone's trust
// policy can't register their role for anyone else. Rows expire (TTL) a day
// after issue; a registration uses them up.
resource "aws_dynamodb_table" "compute_role_codes_table" {
  name         = "${var.environment_name}-compute-role-codes-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "externalId"

  attribute {
    name = "externalId"
    type = "S"
  }

  ttl {
    attribute_name = "expiresAt"
    enabled        = true
  }

  tags = merge(
    local.common_tags,
    {
      "Name"         = "${var.environment_name}-compute-role-codes-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
      "name"         = "${var.environment_name}-compute-role-codes-${data.terraform_remote_state.region.outputs.aws_region_shortname}"
      "service_name" = var.service_name
    },
  )
}
