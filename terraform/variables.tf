variable "aws_account" {}

variable "aws_region" {}

variable "environment_name" {}

variable "service_name" {}

variable "vpc_name" {}

variable "domain_name" {}

variable "api_domain_name" {}

variable "image_tag" {
  description = "Image tag for Lambda function packages"
}

// Platform safety cap for per-user chat & workflow LLM spend. Applied
// axis-by-axis when neither a per-user quota row nor a node `__default__`
// row sets that axis. Keep in sync with the same-named variables in
// compute-node-chat/terraform/variables.tf — both services resolve the
// effective quota the same way; divergent values would make this service's
// "effective quota" endpoint disagree with what chat-service enforces.
variable "default_user_daily_cost_usd" {
  description = "Default per-user daily LLM spend cap (USD) when no quota row is set on the user or the node."
  type        = number
  default     = 1.00
}

variable "default_user_monthly_cost_usd" {
  description = "Default per-user monthly LLM spend cap (USD) when no quota row is set on the user or the node."
  type        = number
  default     = 10.00
}

variable "default_user_per_workflow_usd" {
  description = "Default per-user per-workflow LLM spend cap (USD), reported as the per-execution budget receivers should honor when no quota row is set on the user or the node."
  type        = number
  default     = 0.50
}

variable "lambda_bucket" {
  default = "pennsieve-cc-lambda-functions-use1"
}

# PROVISIONER RUNNER

// Fargate Task Image
variable "image_url" {
  default = "pennsieve/compute-node-aws-provisioner-v2"
}

variable "provisioner_image" {
  description = "Docker image for the compute node provisioner Fargate task"
  default     = "pennsieve/compute-node-aws-provisioner-v2"
}

variable "provisioner_image_tag" {
  description = "Docker image tag for the compute node provisioner Fargate task"
  default     = "latest"
}

# Initial value of the provisioner max-release parameter (change control). A
# release tag vX.Y.Z caps which provisioner release nodes are created/updated
# with; "none" (or anything else) means no ceiling. Terraform only seeds it:
# operators change it with aws ssm put-parameter (see README).
variable "provisioner_max_release" {
  description = "Initial maximum provisioner release (vX.Y.Z) or none"
  default     = "none"
}

variable "container_memory" {
  default = "2048"
}

variable "container_cpu" {
  default = "0"
}

variable "task_memory" {
  default = "2048"
}

variable "task_cpu" {
  default = "512"
}

variable "tier" {
  default = "provisioner"
}

# STORAGE PROVISIONER
variable "storage_provisioner_image" {
  description = "Docker image for the storage node provisioner Fargate task"
  default     = "pennsieve/storage-node-aws-provisioner"
}

variable "storage_provisioner_image_tag" {
  description = "Docker image tag for the storage node provisioner Fargate task"
  default     = "latest"
}

variable "interactive_parent_domain" {
  description = "Per-env parent domain for interactive-session subdomains (per-account zones are {accountKey}.{this}). Must be unique per environment since a hosted-zone name is global — e.g. compute-dev.pennsieve.net (dev), compute.pennsieve.net (prod). Empty = interactive DNS disabled in this env (no zone created, delegation is a no-op). Must match the provisioner shared-infra compute_domain for the env."
  type        = string
  default     = ""
}

variable "interactive_root_zone_name" {
  description = "Pennsieve root zone that delegates to the interactive parent zone (an NS record is added here). Pennsieve-owned and managed in this account."
  type        = string
  default     = "pennsieve.net"
}

locals {

  common_tags = {
    aws_account      = var.aws_account
    aws_region       = data.aws_region.current_region.name
    environment_name = var.environment_name
  }

  # Discover, the web app, and the sites (data.tf) that list the user's
  # compute nodes and connect to notebook sessions.
  site_origins = split(",", data.aws_ssm_parameter.site_origins.insecure_value)
  cors_allowed_origins = concat(
    var.environment_name == "prod" ? ["https://discover.pennsieve.io", "https://app.pennsieve.io"] : ["http://localhost:3000", "https://discover.pennsieve.net", "https://app.pennsieve.net"],
    local.site_origins,
  )

}

# Platform base domain handed to the provisioner (and from it to every node
# function): api., api2., app. and compute.<domain>. Empty lets the
# provisioner derive it from ENV (prod = pennsieve.io, else pennsieve.net);
# an environment on another domain (clin: pennsieve.ai, with ENV=prod) must
# set it.
variable "pennsieve_domain" {
  default = ""
}

# The platform compute node: the one node, in the Pennsieve Admin workspace,
# that every authenticated user may use. Its uuid, not a flag on the record,
# so that opening a node to the whole platform is a reviewed diff here and
# can differ between dev and prod. Empty: there is no platform node. Set the
# same value on workflow-service.
variable "platform_compute_node_uuid" {
  type    = string
  default = ""
}


# The AWS regions a compute node can be created in besides this one, each
# with the short name the platform's buckets of that region end in:
# { "af-south-1" = "afs1" }. Empty: this region only, as before a node's
# region could be chosen. A region listed here must be enabled in the
# customer's AWS account, and needs provisioner v1.60.0 or newer.
#
# This is the one place the regions are set. The service takes the region
# names; the map is an output, which download-service reads to keep archives
# of files in a region in that region (its exports bucket there).
variable "compute_node_regions" {
  type    = map(string)
  default = {}
}
