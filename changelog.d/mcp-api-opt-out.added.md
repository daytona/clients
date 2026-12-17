**Leave the API tools out of a Daytona MCP connection** — `?api=0` on the
hosted or `daytona mcp serve` URL, or `daytona mcp --no-api`, lists neither
`daytona_api_search` nor `daytona_api_read` and leaves out the paragraph of
the server's instructions about them: 14 tools, for clients that should see
only the dedicated sandbox tools. The default is unchanged. `api` cannot
combine with `sandbox`, nor `api=0` with `api_writes=1`.
