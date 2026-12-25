output "service_lambda_arn" {
  value = aws_lambda_function.service_lambda.arn
}

output "service_lambda_invoke_arn" {
  value = aws_lambda_function.service_lambda.invoke_arn
}

output "service_lambda_function_name" {
  value = aws_lambda_function.service_lambda.function_name
}

output "accounts_table_arn" {
  value = aws_dynamodb_table.accounts_table.arn
}

output "accounts_workspace_table_arn" {
  value = aws_dynamodb_table.account_workspace_table.arn
}

output "compute_nodes_table_arn" {
  value = aws_dynamodb_table.compute_resource_nodes_table.arn
}

output "compute_nodes_access_table_arn" {
  value = aws_dynamodb_table.compute_node_access_table.arn
}

output "accounts_table_name" {
  value = aws_dynamodb_table.accounts_table.name
}

output "accounts_workspace_table_name" {
  value = aws_dynamodb_table.account_workspace_table.name
}

output "compute_nodes_table_name" {
  value = aws_dynamodb_table.compute_resource_nodes_table.name
}

output "compute_nodes_access_table_name" {
  value = aws_dynamodb_table.compute_node_access_table.name
}

# Output the Lambda function ARN for other services to use
output "check_access_lambda_arn" {
  value = aws_lambda_function.check_user_node_access.arn
  description = "ARN of the internal check access Lambda function"
}

output "check_access_lambda_invoke_arn" {
  value = aws_lambda_function.check_user_node_access.invoke_arn
  description = "Invoke ARN of the internal check access Lambda function (for API Gateway integrations)"
}

output "check_access_lambda_name" {
  value = aws_lambda_function.check_user_node_access.function_name
  description = "Name of the internal check access Lambda function"
}

# Storage node outputs
output "storage_nodes_table_arn" {
  value = aws_dynamodb_table.storage_nodes_table.arn
}

output "storage_nodes_table_name" {
  value = aws_dynamodb_table.storage_nodes_table.name
}

output "storage_node_workspace_table_arn" {
  value = aws_dynamodb_table.storage_node_workspace_table.arn
}

output "storage_node_workspace_table_name" {
  value = aws_dynamodb_table.storage_node_workspace_table.name
}

// workflow-service reads this table directly to gate run creation, so it needs
// both the name (env var) and the ARN (IAM policy) from remote state.
output "node_quota_table_arn" {
  value = aws_dynamodb_table.node_quota_table.arn
}

output "node_quota_table_name" {
  value = aws_dynamodb_table.node_quota_table.name
}

// download-service reads this table directly to enforce download budgets when
// signing links, so it needs both the name (env var) and the ARN (IAM policy)
// from remote state.
output "storage_node_quota_table_arn" {
  value = aws_dynamodb_table.storage_node_quota_table.arn
}

output "storage_node_quota_table_name" {
  value = aws_dynamodb_table.storage_node_quota_table.name
}

output "chat_user_quota_table_arn" {
  value = aws_dynamodb_table.chat_user_quota_table.arn
}

output "chat_user_quota_table_name" {
  value = aws_dynamodb_table.chat_user_quota_table.name
}

output "chat_user_usage_table_arn" {
  value = aws_dynamodb_table.chat_user_usage_table.arn
}

output "chat_user_usage_table_name" {
  value = aws_dynamodb_table.chat_user_usage_table.name
}

output "storage_read_policy_arn" {
  value       = aws_iam_policy.storage_read.arn
  description = "ARN of the managed IAM policy for storage bucket read access"
}

output "storage_write_policy_arn" {
  value       = aws_iam_policy.storage_write.arn
  description = "ARN of the managed IAM policy for storage bucket write access"
}

output "storage_metadata_policy_arn" {
  value       = aws_iam_policy.storage_metadata.arn
  description = "ARN of the managed IAM policy for storage bucket configuration reads (no object access)"
}

output "cloudformation_template_url" {
  value = local.cfn_template_url
}

output "cloudformation_templates_bucket" {
  value = aws_s3_bucket.cloudformation_templates.id
}

# The regions compute nodes can be created in besides this one, with their
# buckets' short names (variables.tf). download-service reads it.
output "compute_node_regions" {
  value = var.compute_node_regions
}
