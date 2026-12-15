**Retry capacity refusals** — The V2 Python, TypeScript and Go SDKs and the CLI
retry safe create, start and resume requests refused with HTTP 503 or HTTP 429
other than `LIMIT_EXCEEDED`, honoring the server's retry hint within the call's
wait budget. Create retries reuse the same idempotency key and body. No-wait
calls make one attempt.
