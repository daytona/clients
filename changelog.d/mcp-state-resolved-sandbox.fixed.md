**Daytona MCP sandbox metadata cache** — the working-directory metadata and
the process-record cleanup that the Daytona MCP keeps per sandbox are now
keyed by the sandbox ID the API resolved for the call and its toolbox route,
as the working-directory cache of the project tools already was, instead of
by the `sandbox` argument as written. Different spellings of one sandbox ID
share one entry, a sandbox reached on a new route reads its metadata again,
and entries are dropped when the MCP sees the sandbox start, resume, pause,
stop, move or be deleted. The Sandbox MCP keys them by the sandbox UUID its
token names, so every spelling of the ID in its path shares one entry. The
shared module `github.com/daytona/clients/mcp/v2` adds `Env.Route` and
`State.ForgetSandbox` for this.
