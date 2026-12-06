**`.v0` `get_metrics()` raises typed errors** — on a deployment with a
dedicated Analytics API, Python `get_metrics()` (sync and async) raises the
typed errors every other call raises: a deleted sandbox is
`DaytonaNotFoundError`, a rate-limited call `DaytonaRateLimitError` with the
response headers (`Retry-After`), a refused credential
`DaytonaAuthenticationError`. The TypeScript docs no longer say a 401 from
`getMetrics()` there can mean a deleted sandbox or a rate limit. Other
deployments read metrics through the control plane and are unchanged.
