locals {
  # Tagging images by source hash makes a code change build and roll out a new image
  source_dir = "${path.module}/../src"
  source_hash = substr(sha1(join("", [
    for f in sort(fileset(local.source_dir, "**")) : filesha1("${local.source_dir}/${f}")
  ])), 0, 12)
}

resource "aws_ecr_repository" "service" {
  name         = var.project_name
  force_delete = true
}

resource "docker_image" "service" {
  name = "${aws_ecr_repository.service.repository_url}:${local.source_hash}"

  build {
    context = local.source_dir
  }
}

resource "docker_registry_image" "service" {
  name = docker_image.service.name
}

resource "aws_cloudwatch_log_group" "service" {
  name              = "/ecs/${var.project_name}"
  retention_in_days = var.log_retention_days
}

resource "aws_ecs_cluster" "main" {
  name = var.project_name
}

resource "aws_ecs_task_definition" "service" {
  family                   = var.project_name
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.task_cpu
  memory                   = var.task_memory
  execution_role_arn       = data.aws_iam_role.lab_role.arn
  task_role_arn            = data.aws_iam_role.lab_role.arn

  container_definitions = jsonencode([{
    name         = "service"
    image        = docker_registry_image.service.name
    essential    = true
    portMappings = [{ containerPort = var.container_port }]
    stopTimeout  = 120 # lets accepted uploads finish during a deploy
    environment = [
      { name = "AWS_REGION", value = var.aws_region },
      { name = "PORT", value = tostring(var.container_port) },
      { name = "ALBUMS_TABLE", value = aws_dynamodb_table.main["albums"].name },
      { name = "PHOTOS_TABLE", value = aws_dynamodb_table.main["photos"].name },
      { name = "COUNTERS_TABLE", value = aws_dynamodb_table.main["counters"].name },
      { name = "PHOTOS_BUCKET", value = terraform_data.photos_bucket.output.name },
      # Collect garbage harder as the task nears its memory limit
      { name = "GOMEMLIMIT", value = "${floor(var.task_memory * 0.85)}MiB" },
    ]
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        "awslogs-group"         = aws_cloudwatch_log_group.service.name
        "awslogs-region"        = var.aws_region
        "awslogs-stream-prefix" = "ecs"
      }
    }
  }])
}

resource "aws_ecs_service" "service" {
  name                              = var.project_name
  cluster                           = aws_ecs_cluster.main.id
  task_definition                   = aws_ecs_task_definition.service.arn
  desired_count                     = var.task_count
  launch_type                       = "FARGATE"
  health_check_grace_period_seconds = 30
  wait_for_steady_state             = true

  network_configuration {
    subnets          = aws_subnet.public[*].id
    security_groups  = [aws_security_group.ecs.id]
    assign_public_ip = true
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.service.arn
    container_name   = "service"
    container_port   = var.container_port
  }

  depends_on = [aws_lb_listener.http, aws_route_table_association.public, aws_vpc_endpoint.gateway]
}
