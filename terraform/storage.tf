locals {
  # table name => partition key
  tables = {
    albums   = "album_id"
    photos   = "photo_id"
    counters = "album_id"
  }
}

resource "aws_dynamodb_table" "main" {
  for_each     = local.tables
  name         = "${var.project_name}-${each.key}"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = each.value

  attribute {
    name = each.value
    type = "S"
  }
}

data "aws_caller_identity" "current" {}

locals {
  photos_bucket = "${var.project_name}-photos-${data.aws_caller_identity.current.account_id}"
}

# Learner Lab denies s3:GetBucketObjectLockConfiguration, which aws_s3_bucket
# always calls, so the AWS CLI creates the bucket instead. Versioning stays off
# (the default): a deleted photo must really be gone.
resource "terraform_data" "photos_bucket" {
  input = {
    name   = local.photos_bucket
    region = var.aws_region
  }
  triggers_replace = [local.photos_bucket, var.aws_region]

  provisioner "local-exec" {
    command = "aws s3 mb s3://${self.input.name} --region ${self.input.region}"
  }

  provisioner "local-exec" {
    when    = destroy
    command = "aws s3 rb s3://${self.input.name} --region ${self.input.region} --force"
  }
}

resource "aws_s3_bucket_public_access_block" "photos" {
  bucket                  = terraform_data.photos_bucket.output.name
  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

# Cleans up parts left behind if a task dies in the middle of an upload
resource "aws_s3_bucket_lifecycle_configuration" "photos" {
  bucket = terraform_data.photos_bucket.output.name

  rule {
    id     = "abort-incomplete-uploads"
    status = "Enabled"
    filter {}

    abort_incomplete_multipart_upload {
      days_after_initiation = 1
    }
  }
}
