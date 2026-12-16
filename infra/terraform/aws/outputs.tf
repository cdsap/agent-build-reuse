output "bucket_name" {
  value = aws_s3_bucket.cache.id
}

output "remote_uri" {
  value = "s3://${aws_s3_bucket.cache.id}/${var.object_prefix}"
}

output "github_read_role_arn" {
  value = aws_iam_role.github["read"].arn
}

output "github_write_role_arn" {
  value = aws_iam_role.github["write"].arn
}
