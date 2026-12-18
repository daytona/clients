**MCP API tools: credential names** — API tool results also show
`[redacted]` for the value of a free-form map key (such as a sandbox label)
named like `authorization`, `cookie`, `session`, `bearer`, `jwt`, `dsn`,
`connection_string`, `cert` / `certificate` or `otp`. Short names match only
as a whole word of the key (`otp_code`, not `rootPath`). The response filter
and the API index generator now read one shared list.
