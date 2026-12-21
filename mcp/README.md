# Daytona sandbox tools for MCP

`github.com/daytona/clients/mcp/v2` supplies the sandbox tools behind
Daytona's two MCP servers: the project-scoped Daytona MCP and the
single-sandbox Sandbox MCP.

Package `sandboxtools` contains tool definitions, execution and instructions.
Package `sandboxtest` provides a reusable test daemon.

The tool contract (names, inputs, annotations and error codes) is stable
within 2.x, except that `destructiveHint` or `openWorldHint` may turn from
`false` to `true`, which can only make a client more careful. Outputs may
gain fields and tools may be added. The Go API
carries no compatibility promise; consumers pin exact module versions.

Licensed under Apache-2.0.
