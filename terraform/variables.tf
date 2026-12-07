variable "aws_region" {
  description = "ChaosArena runs in us-west-2, so stay there for the lowest latency"
  type        = string
  default     = "us-west-2"
}

variable "project_name" {
  type    = string
  default = "album-store"
}

variable "container_port" {
  type    = number
  default = 8080
}

variable "task_count" {
  type    = number
  default = 4
}

# Fargate network bandwidth grows with task size, which matters for large uploads
variable "task_cpu" {
  type    = number
  default = 2048
}

variable "task_memory" {
  description = "Each in-flight upload can buffer about 72 MB"
  type        = number
  default     = 4096
}

variable "log_retention_days" {
  type    = number
  default = 7
}
