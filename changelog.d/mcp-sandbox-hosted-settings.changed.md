**Sandbox MCP refuses hosted settings by name** — `daytona mcp serve
--sandbox-token-issuer` now also refuses `DAYTONA_MCP_OAUTH_CLIENT_ID`,
`DAYTONA_MCP_OAUTH_CLIENT_SECRET`, `DAYTONA_MCP_API_RESOURCE` and the new
`DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE` (it already refused
`DAYTONA_MCP_OAUTH_ISSUER` and `DAYTONA_MCP_RELAY_SECRET`), and the startup
error names the variable. Previously the first three were ignored in this
mode; unset them where the Sandbox MCP shares an environment with the hosted
Daytona MCP.
