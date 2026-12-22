**Error codes in `daytona mcp serve` tool-call analytics**: when the operator
has set `DAYTONA_MCP_POSTHOG_TOKEN`, the event for a failed tool call now
carries the call's error code as `daytona_error_code` (`NOT_FOUND`, for
example, or `UNKNOWN` when the failure has none), the same code the server's
tool-call log records. Error text is still never sent. The `$mcp_unknown_tool`
event, sent when a client calls a tool the server does not list, no longer
creates a person profile, like the tool-call events.
