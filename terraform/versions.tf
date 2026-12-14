terraform {
  required_version = ">= 1.16.0, < 2.0.0"

  # Callers resolve providers for the entire root module. The lock file pins
  # the versions used when this directory is initialized as a root.
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.56"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.9"
    }
    tls = {
      source  = "hashicorp/tls"
      version = "~> 4.4"
    }
  }

  # Partial configuration: bucket, key, region, and KMS key come from
  # -backend-config so no environment's coordinates are baked into the module.
  # `use_lockfile` is S3-native state locking, which supersedes the DynamoDB
  # table this Terraform line deprecates.
  backend "s3" {
    encrypt      = true
    use_lockfile = true
  }
}
