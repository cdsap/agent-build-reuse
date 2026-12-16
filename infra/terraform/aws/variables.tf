variable "bucket_name" {
  description = "Globally unique S3 bucket name."
  type        = string
}

variable "github_repository" {
  description = "GitHub owner/repo allowed to assume the roles."
  type        = string
  validation {
    condition     = can(regex("^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$", var.github_repository))
    error_message = "Use an exact owner/repo without wildcards."
  }
}

variable "write_branch" {
  description = "Only this branch may assume the write role; pull request subjects cannot."
  type        = string
  default     = "main"
  validation {
    condition     = length(var.write_branch) > 0 && !can(regex("[?*]", var.write_branch))
    error_message = "write_branch must be a nonempty literal branch name."
  }
}

variable "github_oidc_provider_arn" {
  description = "Existing token.actions.githubusercontent.com IAM OIDC provider ARN, or null to create one."
  type        = string
  default     = null
}

variable "object_prefix" {
  description = "Dedicated object key prefix within the bucket."
  type        = string
  default     = "abr-v1"
  validation {
    condition     = can(regex("^[A-Za-z0-9_-]+(/[A-Za-z0-9_-]+)*$", var.object_prefix))
    error_message = "Use a nonempty prefix with literal path components and no wildcards."
  }
}

variable "bucket_ttl_days" {
  description = "Hard object retention limit; expiration is independent of checkpoint reachability."
  type        = number
  default     = 7
  validation {
    condition     = var.bucket_ttl_days >= 1 && floor(var.bucket_ttl_days) == var.bucket_ttl_days
    error_message = "bucket_ttl_days must be a positive integer."
  }
}

variable "force_destroy_bucket" {
  description = "Permit terraform destroy to remove cached objects."
  type        = bool
  default     = true
}
