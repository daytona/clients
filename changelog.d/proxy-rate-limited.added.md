**Proxy rate limits in the codes catalog** — `RATE_LIMITED` (HTTP 429), which
the Daytona proxy returns when an organization rate or concurrency limit
refuses a request, is listed among the proxy's codes (`PROXY_ERROR_CODES`) with
its `retry_after_seconds` extra. It raises the same rate-limit error as the
API's (`RateLimitError` in Python and TypeScript, `ErrRateLimited` in Go).
