# Ephemeral AWS checkpoint store

This module provisions an S3 bucket with AES256 server-side encryption, all four public-access blocks, a TLS-only bucket policy, a seven-day lifecycle expiration, and GitHub Actions OIDC read and write roles. Configure the AWS provider in the calling root module.

```hcl
provider "aws" {
  region = "us-east-1"
}

module "build_reuse" {
  source            = "./infra/terraform/aws"
  bucket_name       = "my-unique-build-reuse-cache"
  github_repository = "owner/repository"
  write_branch      = "main"
  bucket_ttl_days   = 7
  # If the account already has GitHub's OIDC provider:
  # github_oidc_provider_arn = "arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com"
}
```

The read role trusts subjects for the exact repository, including pull requests, and allows only listing and reading the dedicated `abr-v1/` prefix. The write role trusts only the configured branch subject and additionally allows object writes and deletion (including GC). GitHub environments use different subjects and are not allowed by the write role. Never give untrusted pull requests the write role. OIDC audience is restricted to `sts.amazonaws.com`.

In GitHub Actions, use `permissions: { contents: read, id-token: write }` and `aws-actions/configure-aws-credentials` with `role-to-assume` set to the appropriate role output and `aws-region` set to the bucket region. It exports the temporary AWS environment credentials used by the CLI. Use `remote_uri` for `--remote`.

Lifecycle expiration is a hard TTL based on object age, independent of GC reference tracking: a retained checkpoint can lose an older shared blob. This module is intended for disposable build acceleration data, not durable backups. Set a longer TTL when necessary. Incomplete multipart uploads expire after one day. Objects outside the configured prefix are not expired. Bucket versioning is not enabled.

`force_destroy_bucket` defaults to true for ephemeral stacks; set it to false to prevent Terraform from destroying a nonempty bucket. The module creates no access keys or long-lived application secrets. Reuse an existing GitHub OIDC provider when creating multiple stacks in the same account.

Validate with `terraform init -backend=false`, `terraform validate`, and `terraform test` (mocked provider tests require Terraform 1.7+). These checks do not deploy resources.

See the [AWS OIDC trust guidance](https://docs.aws.amazon.com/IAM/latest/UserGuide/id_roles_create_for-idp_oidc.html) and [Terraform lifecycle resource](https://registry.terraform.io/providers/hashicorp/aws/latest/docs/resources/s3_bucket_lifecycle_configuration).
