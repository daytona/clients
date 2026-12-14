**Sandbox access scope for the hosted MCP** — with the hosted operator setting
`DAYTONA_MCP_OAUTH_ADVERTISE_SCOPE=true`, `daytona mcp serve` lists the sandbox
access scope, `sandboxes-access`, with `offline_access` in its protected
resource metadata and its `401` challenge. When the platform answers with its
sandbox access scope refusal and the client's token lacks the scope, the
request gets a `403` `insufficient_scope` challenge, and MCP clients that
support step-up authorization ask the user to authorize again; other refusals
stay tool errors.
