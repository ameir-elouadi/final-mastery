resource "aws_lb" "main" {
  name               = var.project_name
  load_balancer_type = "application"
  subnets            = aws_subnet.public[*].id
  security_groups    = [aws_security_group.alb.id]
  idle_timeout       = 300 # must stay below the server's 10 minute idle timeout
}

resource "aws_lb_target_group" "service" {
  name                 = var.project_name
  port                 = var.container_port
  protocol             = "HTTP"
  vpc_id               = aws_vpc.main.id
  target_type          = "ip"
  deregistration_delay = 60

  # Upload costs vary widely, so send requests to the least busy task
  load_balancing_algorithm_type = "least_outstanding_requests"

  # Tolerant on purpose: replacing a task that is merely busy would lose its uploads
  health_check {
    path                = "/health"
    matcher             = "200"
    interval            = 15
    timeout             = 10
    healthy_threshold   = 2
    unhealthy_threshold = 5
  }
}

resource "aws_lb_listener" "http" {
  load_balancer_arn = aws_lb.main.arn
  port              = 80
  protocol          = "HTTP"

  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.service.arn
  }
}
