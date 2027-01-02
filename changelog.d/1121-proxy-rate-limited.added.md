**Proxy rate limits in the codes catalog** — `RATE_LIMITED` (HTTP 429), which
the Daytona proxy returns when an organization rate or concurrency limit
refuses a request, is listed among the proxy's codes (`PROXY_ERROR_CODES`) with
its `retry_after_seconds` extra. Python and TypeScript raise `RateLimitError`
for it, as for the API's; in Go, match it with `errors.Is(err, ErrRateLimited)`.
The Daytona MCP reports it as not delivered, with the retry delay, as it does
the API's.
