#!/usr/bin/env bash
# Runs the service on :18080 against local DynamoDB and S3. Never touches AWS.
set -euo pipefail
cd "$(dirname "$0")"

unset AWS_PROFILE AWS_SESSION_TOKEN
export AWS_ACCESS_KEY_ID=localtest AWS_SECRET_ACCESS_KEY=localtest AWS_REGION=us-west-2
export AWS_CONFIG_FILE=/dev/null AWS_SHARED_CREDENTIALS_FILE=/dev/null AWS_PAGER=""
export AWS_ENDPOINT_URL_DYNAMODB=http://localhost:18000
export AWS_ENDPOINT_URL_S3=http://localhost:19000 S3_PATH_STYLE=true
export ALBUMS_TABLE=albums PHOTOS_TABLE=photos COUNTERS_TABLE=counters PHOTOS_BUCKET=photos PORT=18080

docker compose up -d
for _ in $(seq 60); do
  curl -s -o /dev/null localhost:18000 && curl -sf -o /dev/null localhost:19000/health && break
  sleep 0.5
done

create_table() {
  aws dynamodb describe-table --table-name "$1" >/dev/null 2>&1 ||
    aws dynamodb create-table --table-name "$1" --billing-mode PAY_PER_REQUEST \
      --attribute-definitions "AttributeName=$2,AttributeType=S" \
      --key-schema "AttributeName=$2,KeyType=HASH" >/dev/null
}
create_table albums album_id
create_table photos photo_id
create_table counters album_id
aws s3api head-bucket --bucket photos >/dev/null 2>&1 || aws s3 mb s3://photos

cd src
go build -o ../bin/server ./cmd/server
exec ../bin/server
