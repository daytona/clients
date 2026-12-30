**`SERVICE_UNAVAILABLE` retry hint** — the error-code catalogs
(`codes.API_CODE_EXTRAS` in Python, `API_CODE_EXTRAS` in TypeScript) list
`retry_after_seconds` for `SERVICE_UNAVAILABLE` (HTTP 503), which the API can
now send. Errors already carried the hint as `retry_after_seconds` /
`retryAfterSeconds` / `RetryAfterSeconds` when the body had one.
