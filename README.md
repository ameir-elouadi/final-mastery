# Album Store (ChaosArena v1-album-store)

Go service on ECS Fargate behind an ALB, with metadata in DynamoDB and photo files in S3.
The contract is in [album-store.openapi.yaml](album-store.openapi.yaml) and the report is in [REPORT.md](REPORT.md).

## How it works

**Upload.** The handler streams the file to S3 while the client is still sending it. Once the last
byte arrives it assigns `seq`, saves the photo as `processing` and returns 202. A goroutine waits
for S3 to finish and sets `completed` or `failed`. Memory is bounded at about 72 MB per upload.

**Sequence numbers.** `seq` comes from an atomic DynamoDB `ADD` on a per-album counter, so it is
unique across tasks. It is assigned after the file is received, so rejected uploads leave no gaps.

**Delete.** Metadata goes first, then the file. The background step only updates a photo that still
exists; if the photo was deleted mid-upload, it removes the file instead of bringing it back.

**Photo URLs** are presigned (1 hour, renewed on every GET) and stop working once the file is deleted.

**List.** `GET /albums` scans all pages in 8 parallel segments with consistent reads. Concurrent
calls share a scan, but only one that starts after they arrive, so results are never stale.

## Known trade-offs

- If a task crashes between the 202 and the end of its S3 upload, that photo is lost and reports
  `failed` after 15 minutes. Normal deploys are safe: a stopping task finishes its uploads first.
- Uploading to an album that does not exist is accepted, because the contract defines only 202 and 400.
- `GET /albums` gets slower as albums accumulate, since it must return all of them.

## Test locally (no AWS)

    ./run-local.sh                       # terminal 1: service on :18080
    cd src && go test -race ./...        # terminal 2
    go run ./cmd/check -load             # contract checks, then load
    docker compose down -v               # clean up (from this folder)

On macOS, large uploads over loopback can fail with "no buffer space available". That is a limit
on the test client's side; lower it with `-large-mb 10`.

## Deploy

Needs Docker running, the AWS CLI, and current Learner Lab credentials.

    cd terraform
    export DOCKER_HOST=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
    terraform init && terraform apply
    cd ../src && go run ./cmd/check -url "$(terraform -chdir=../terraform output -raw base_url)" -load

Defaults are 4 tasks of 2 vCPU / 4 GB. Run `terraform destroy` when finished; it deletes all data.

## Submit

    curl -X POST http://chaosarena-alb-1300766788.us-west-2.elb.amazonaws.com/submit \
      -H "Content-Type: application/json" \
      -d '{"email":"YOU@northeastern.edu","nickname":"NICKNAME","base_url":"BASE_URL","contract":"v1-album-store"}'
