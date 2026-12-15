**Tool-call analytics for `daytona mcp serve`** — a hosted Daytona MCP can
send one PostHog event per tool call when the operator sets
`DAYTONA_MCP_POSTHOG_TOKEN` (and optionally `DAYTONA_MCP_POSTHOG_HOST`). The
event holds the tool name, outcome, error category, duration, client name and
version, and the caller's user or API key ID and organization; never tool
arguments, results, error text, or a person profile, and the tool schemas do
not change. Off when unset. `daytona mcp` (stdio) never sends analytics, and
the Sandbox MCP (`--sandbox-token-issuer`) refuses both settings.
