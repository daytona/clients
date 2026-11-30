**Events ticket retries honour the server's retry hint** — when a request for
an events ticket is refused with a retry hint (HTTP 429 with `Retry-After`, or
`retry_after_seconds` / `retryAfterMs` in the body), Python and TypeScript wait
at least that long before the next attempt, up to the 30-second reconnect
backoff cap, instead of retrying within a fraction of a second. The Go SDK
already waited for the hint.
