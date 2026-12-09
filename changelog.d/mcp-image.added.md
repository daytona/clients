**MCP container image** — each CLI release that carries the MCP server is also published as
`ghcr.io/daytona/mcp:vX.Y.Z` (linux/amd64 and linux/arm64): the released Linux
binary, unmodified, running `daytona mcp serve` as a non-root user. It serves
the Daytona MCP, or the Sandbox MCP with `--sandbox-token-issuer`.
