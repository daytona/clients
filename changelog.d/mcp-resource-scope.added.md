**Sandbox access scope for the hosted MCP** — with the hosted operator setting
`DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE=true`, `daytona mcp serve` lists the sandbox
access scope, `sandboxes-access`, with `offline_access` in its protected
resource metadata and its `401` challenge. A connection authorized without the
scope that the platform refuses gets a `403` `insufficient_scope` challenge, so
the MCP client asks the user to authorize it again.
