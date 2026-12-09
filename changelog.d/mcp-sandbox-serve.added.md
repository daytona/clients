**Sandbox MCP server** — `daytona mcp serve --sandbox-token-issuer` serves
the Sandbox MCP beside a toolbox proxy, at a sandbox's toolbox URL plus
`/mcp`, for sandbox access tokens: it verifies each token, lists the tools
its operations grant, and forwards it to the proxy's toolbox routes.
