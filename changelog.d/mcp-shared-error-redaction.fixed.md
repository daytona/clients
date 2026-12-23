**MCP shared lookups without another request's credential** — When requests
share one credential exchange, project token, sandbox lookup or access-token
mint, the hosted Daytona MCP and `daytona mcp` now remove the credentials the
lookup used from its error before any waiting request receives it. The region
catalog an organization's callers share keeps only a successful fetch: a
failed or cancelled fetch is returned to the caller that made it, and the next
caller fetches the catalog with its own credential.
