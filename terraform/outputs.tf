output "base_url" {
  description = "Submit this as base_url"
  value       = "http://${aws_lb.main.dns_name}"
}

output "log_group" {
  value = aws_cloudwatch_log_group.service.name
}
