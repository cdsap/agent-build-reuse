mock_provider "aws" {}

variables {
  bucket_name       = "abr-module-test"
  github_repository = "example/project"
}

run "secure_ephemeral_store" {
  command = apply

  assert {
    condition     = aws_s3_bucket_server_side_encryption_configuration.cache.rule[*].apply_server_side_encryption_by_default[*].sse_algorithm == tolist([tolist(["AES256"])])
    error_message = "Bucket must use AES256 encryption."
  }
  assert {
    condition     = aws_s3_bucket_public_access_block.cache.block_public_acls && aws_s3_bucket_public_access_block.cache.block_public_policy && aws_s3_bucket_public_access_block.cache.ignore_public_acls && aws_s3_bucket_public_access_block.cache.restrict_public_buckets
    error_message = "All public access controls must be enabled."
  }
  assert {
    condition     = one(aws_s3_bucket_lifecycle_configuration.cache.rule).expiration[0].days == 7 && one(aws_s3_bucket_lifecycle_configuration.cache.rule).filter[0].prefix == "abr-v1/"
    error_message = "TTL must expire only the configured prefix after seven days."
  }
  assert {
    condition     = jsondecode(aws_iam_role.github["write"].assume_role_policy).Statement[0].Condition.StringLike["token.actions.githubusercontent.com:sub"] == "repo:example/project:ref:refs/heads/main" && jsondecode(aws_iam_role.github["read"].assume_role_policy).Statement[0].Condition.StringEquals["token.actions.githubusercontent.com:aud"] == "sts.amazonaws.com" && jsondecode(aws_iam_role.github["read"].assume_role_policy).Statement[0].Condition.StringLike["token.actions.githubusercontent.com:sub"] == "repo:example/project:*"
    error_message = "Trust must constrain repository, write branch and audience."
  }
  assert {
    condition     = jsondecode(aws_iam_role_policy.store["read"].policy).Statement[1].Action == ["s3:GetObject"] && contains(jsondecode(aws_iam_role_policy.store["write"].policy).Statement[1].Action, "s3:DeleteObject")
    error_message = "Read role must not write; write role must support GC."
  }
}

run "reuse_oidc_provider" {
  command = plan
  variables {
    github_oidc_provider_arn = "arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com"
  }
  assert {
    condition     = length(aws_iam_openid_connect_provider.github) == 0
    error_message = "An existing OIDC provider must be reused."
  }
}

run "reject_unsafe_inputs" {
  command = plan
  variables {
    github_repository = "example/*"
    write_branch      = "*"
    object_prefix     = "abr/*"
    bucket_ttl_days   = 0
  }
  expect_failures = [var.github_repository, var.write_branch, var.object_prefix, var.bucket_ttl_days]
}
