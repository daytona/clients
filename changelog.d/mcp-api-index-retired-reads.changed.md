**MCP API tools: retired and deprecated reads**: `daytona_api_search` no
longer returns `get_sandbox_usage`, a retired endpoint that always answers
`410 GONE`, and `daytona_api_read` refuses it before sending a request. For
the deprecated `list_images`, `list_secrets`, `list_snapshots` and
`list_volumes`, search now returns `search_images`, `search_secrets`,
`search_snapshots` and `search_volumes` first and shows each deprecated
operation with its `replacement`. The deprecated lists stay callable. When a
deployment serves only one of a list and its search, the error for the other
names the one to call instead.
