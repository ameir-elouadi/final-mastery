# Final Mastery: Album Store Report

### 1. How many submissions before passing all critical scenarios, and what was the most common failure?

The first submission passed every scenario, so there was no common ChaosArena failure. The problems came earlier, in local testing and deployment.

### 2. Where are photo files stored, and why?

In a private S3 bucket, served through presigned URLs. All tasks can reach it, unlike a container's local disk, and it handles 200 MB files, which DynamoDB cannot (400 KB item limit). Deleting the object also makes its old URL stop working, which the contract requires.

### 3. Describe the deployment setup.

Four ECS Fargate tasks (2 vCPU, 4 GB each) run the same Go container across two availability zones in us-west-2, behind an Application Load Balancer. They reach DynamoDB and S3 through VPC gateway endpoints. The tasks keep no shared state in memory, so any task can serve any request. Terraform creates everything, and the image is stored in ECR.

### 4. Did you use a reverse proxy or load balancer?

Yes, an Application Load Balancer. It provides the single public URL, checks `/health`, and sends each request to the task with the fewest outstanding requests, because a 200 MB upload costs far more than an album read. Its health check is deliberately tolerant, so a busy task is not replaced in the middle of an upload.

### 5. How does the background worker get notified of a new photo?

There is no queue or polling. The worker is a goroutine in the task that received the upload, and it waits on a Go channel. The handler streams the file to S3 while the client is still sending it. After the 202, the goroutine waits for S3 to finish and sets the status to `completed`. This avoids a queue hop, but it is less durable than the SQS design from the flash-sale assignment.

### 6. Why must `seq` be assigned in the POST handler, and how is it correct under concurrency?

The client needs `seq` in the 202 response, and background workers finish in an unpredictable order, so a small photo could overtake an earlier large one. The handler uses an atomic DynamoDB `ADD` on a per-album counter, so two tasks can never get the same number. It runs only after a valid file has arrived, so rejected uploads leave no gaps. A local test of 80 uploads, 40 at a time across two albums, gave exactly 1 to 40 in each.

### 7. What happens if the worker crashes halfway through a photo?

The photo is lost and the client must upload it again. Its record stays `processing` and is reported as `failed` after 15 minutes, and S3 removes leftover upload parts after a day. If only the S3 upload fails, the photo is marked `failed` right away. During a normal deploy, a stopping task finishes its accepted uploads first; we tested this locally by stopping the server mid-upload.

### 8. What does the database schema look like?

Three DynamoDB tables:

| Table | Partition key | Other attributes | Why separate |
|---|---|---|---|
| `albums` | `album_id` | title, description, owner | Listing albums never reads photo data |
| `photos` | `photo_id` | album_id, seq, status, created_at | Spreads writes even when all uploads go to one album |
| `counters` | `album_id` | seq | Updating an album cannot reset its counter |

### 9. Did you add any indexes?

No. Every lookup uses a table's primary key, so a secondary index would add write cost without speeding anything up. The one exception is `GET /albums`, which must return every album, so it scans the table in 8 parallel segments.

### 10. Which load scenario was hardest, and what bottleneck did you discover?

None lost points, but S11 (concurrent album creates) showed the clearest bottleneck: p95 was 9 ms while p99 was 661 ms. CloudWatch showed about 1,450 throttled writes on the `albums` table during the run. The likely cause is that the on-demand table had been recreated minutes earlier and had not scaled up yet, so some writes were retried. The servers were not the limit: average CPU peaked at about 10%.

### 11. What was the single most impactful change for the load test scores?

There was only one submission, so there is no before-and-after score to compare. The design choice we expect mattered most is streaming uploads to S3 while they are still arriving, instead of saving the whole file first. In S15, p95 was 3.8 s to the 202 and 5.8 s to `completed`.

### 12. How did you handle concurrent writes?

DynamoDB does the coordination, so the tasks need no locks. Album creates are single-item puts keyed by `album_id`, so repeating one overwrites the same record instead of adding another. Photo numbers use the atomic counter. Status updates apply only if the photo still exists, so a photo deleted mid-upload cannot come back.

### 13. Describe a specific bug and how you diagnosed it.

The first deployment failed while creating the S3 bucket. The Terraform error showed a 403 on `s3:GetBucketObjectLockConfiguration`, explicitly denied by a Learner Lab policy. The bucket itself had been created; Terraform's bucket resource was failing when it read back a setting we don't use. The fix was to have Terraform create the bucket through the AWS CLI.

### 14. How did you test locally before submitting?

- **Unit tests** with Go's race detector cover cases such as deleting a photo while it is processing and a truncated upload.
- **A contract checker** (`src/cmd/check`) ran against local stand-ins for DynamoDB and S3 in Docker, covering correctness and load with files up to 200 MB.
- **The same checker** then ran against the AWS deployment before submission, with smaller files.

### 15. With another week, what is the one thing you would change?

I would fix the durability gap in question 7: finish storing the file in S3 before returning the 202, then hand the remaining work to an SQS queue so another task can take over after a crash. This would make the 202 slower, so I would measure the effect on S15 before keeping it.

### 16. How did you add value over and above what Claude could do?

Sure, AI can perform most computing tasks better than humans, but humans will inherently always carry more value than any AI in terms of our ability to think, feel, and understand as humans. This is something that is impossible for AI. During mock interviews, when our group is walking through our code and explaining system design choices, there are interactions between us that could never be replaced by AI. The questions asked from a place of curiosity and learning, the jokes and laughter, and moments of silence when we have no answer. These all come from being a human. There is beauty in our imperfect nature that makes others feel more human. In the age of AI, the value of humans that will never be taken away by AI is our ability to make others feel human.
