# Asynchronous Image Tasks

Asynchronous image tasks let clients submit long-running OpenAI-compatible image requests without keeping one HTTP connection open. This avoids proxy/CDN response timeouts such as Cloudflare 524 while preserving the existing image routing, billing, moderation, concurrency, and failover behavior.

## Endpoints

The authenticated gateway exposes both `/v1` paths and their existing no-prefix aliases:

```text
POST /v1/images/generations/async
POST /v1/images/edits/async
GET  /v1/images/tasks/{task_id}
```

The aliases are `/images/generations/async`, `/images/edits/async`, and `/images/tasks/{task_id}`.

Only OpenAI and Grok groups are supported. Requests use the same JSON or multipart payload as the corresponding synchronous endpoint. Streaming image requests are rejected because a polled task returns one final JSON result.

## Delivery and retries in this build

The default wiring (ProvideImageTaskService) uses Redis for task metadata and a bounded, process-local buffer for generated results. It does not require object storage. Do not store generated images in Redis. The alternative uploader and resolver constructors are not the default delivery contract.

- After a 202, keep the task ID and poll with the original API key. Retry transient GET errors with backoff, not a fresh generation. The studio pauses after six consecutive transient poll failures and allows manual resumption. A network error on submission is not evidence that a job was rejected. Only the explicit disabled-feature 404 allows synchronous fallback.
- Task metadata lasts up to one hour after the last state change. Set image_task_result_ttl_seconds to a shorter positive value to shorten terminal retention. A terminal transition is accepted only once. A result can be fetched for at most two minutes after the first authenticated GET, never beyond the original expiry. Reads do not renew it. Listing tasks does not fetch images. DELETE /v1/images/tasks/{task_id} removes a terminal task and its local result. A running task cannot be deleted.
- Route task lookups to the generating instance. A restart or instance switch can leave metadata without the corresponding bytes: expect 410 IMAGE_RESULT_UNAVAILABLE, not an empty success. The asynchronous buffer is capped at 256 MiB per process. A full buffer reports a delivery error, not a reason to regenerate automatically.

### Non-streaming OpenAI image requests

Send a unique Idempotency-Key per intended operation and keep it stable for retries. The identity also includes authenticated user, API key, group, model, session, normalized endpoint and request content. Multipart boundaries do not affect it. Use the same fields, upload order and files. Omit the header for legacy clients: identical concurrent requests still share protection, but repeating an ordinarily delivered synchronous success starts a new generation.

- The original request owns a shared reservation across accounts. Another asynchronous submission receives the existing task ID when available. A synchronous retry of an asynchronous operation receives 409 image_task_exists and Location. A synchronous request still running returns 409 image_in_progress and Retry-After: 3 to duplicates.
- A synchronous result with an operation ID, or a detected cancellation or broken response write, may be retrieved by repeating the original POST on the same instance for five minutes. A replay returns the original JSON with X-Image-Replayed: true and skips dispatch and usage recording. This buffer is capped at 128 MiB. Missing results return 410. A successful socket write alone cannot prove end-user receipt.
- Historical failures are a scheduling preference. For 30 seconds after a retryable image failure, a new submission prefers another eligible account. If there is none, it can use the original account immediately. A normal selection pass still enforces account, group, size, concurrency and user restrictions. Never retry the same account twice within one automatic failover chain. If an asynchronous task definitively failed, polling the old ID keeps its failure and resubmission can create a new task.
- An upstream 504 stops automatic rotation. The same explicit operation ID or asynchronous task retains its timeout for five minutes. A fresh, unkeyed synchronous POST after a 504 can start another paid generation. A 504 does not establish whether the supplier charged for the previous attempt. Disable automatic POST retries and verify the outcome first. Ambiguous transport errors and incomplete responses block execution for 30 minutes (409 image_outcome_unknown on retry). Reads do not renew these windows.
- Only a complete response containing image data is a success. A 200 error envelope or empty data array is not an image. No heartbeat is needed for background execution. Streams use the shared account preference without replaying buffered image data.
- If a later generation in a split batch fails after at least one success, the response preserves available images, `requested_count`, `completed_count` and `partial_error.code=image_partial_result`. Usage includes only completed outputs. Do not retry the entire batch. Partial synchronous results are eligible for five-minute recovery even without an operation ID.

## Submit a task

```bash
curl -i https://api.example.com/v1/images/generations/async \
  -H 'Authorization: Bearer sk-...' \
  -H 'Content-Type: application/json' \
  -d '{
    "model": "gpt-image-1",
    "prompt": "A lighthouse during a winter storm",
    "size": "1536x1024"
  }'
```

The server stores the initial task in Redis and responds with `202 Accepted`:

```json
{
  "id": "imgtask_0123456789abcdef",
  "task_id": "imgtask_0123456789abcdef",
  "object": "image.generation.task",
  "status": "processing",
  "created_at": 1784092800,
  "expires_at": 1784096400,
  "poll_url": "/v1/images/tasks/imgtask_0123456789abcdef"
}
```

`Location` contains the polling path and `Retry-After: 3` provides the recommended polling interval.

## Poll a task

Use the same API key that submitted the task:

```bash
curl https://api.example.com/v1/images/tasks/imgtask_0123456789abcdef \
  -H 'Authorization: Bearer sk-...'
```

While work is in progress:

```json
{
  "id": "imgtask_0123456789abcdef",
  "task_id": "imgtask_0123456789abcdef",
  "object": "image.generation.task",
  "status": "processing",
  "created_at": 1784092800,
  "expires_at": 1784096400
}
```

On success, `result` mirrors the synchronous image API body. Both `data[].url` and `data[].b64_json` are supported:

```json
{
  "id": "imgtask_0123456789abcdef",
  "task_id": "imgtask_0123456789abcdef",
  "object": "image.generation.task",
  "status": "completed",
  "http_status": 200,
  "image_url": "https://...",
  "result": {
    "created": 1784092923,
    "data": [{"url": "https://..."}]
  },
  "created_at": 1784092800,
  "completed_at": 1784092923,
  "expires_at": 1784096523
}
```

For URL responses, `image_url` mirrors the first `data[].url` for simple clients. On failure, the task reaches `failed` and exposes the original OpenAI-compatible error object where available:

```json
{
  "id": "imgtask_0123456789abcdef",
  "task_id": "imgtask_0123456789abcdef",
  "object": "image.generation.task",
  "status": "failed",
  "http_status": 502,
  "error": {
    "type": "api_error",
    "message": "Upstream request failed"
  },
  "created_at": 1784092800,
  "completed_at": 1784092923,
  "expires_at": 1784096523
}
```

Submit and poll responses include `Cache-Control: no-store`. The execution context defaults to 30 minutes. Already-dispatched image calls may finish under their own bounded drain timeout. `expires_at` refers to metadata, not guaranteed availability of image bytes.

Task ownership is scoped to both user and API key. Unknown task IDs and IDs owned by another key both return `404`, avoiding task-existence disclosure. Polling remains available when the completed generation used the key's remaining balance; normal authentication, disabled-key, user, IP, and group checks still apply.
