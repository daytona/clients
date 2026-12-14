**MCP sandbox creates** — `sandbox_create` and the `daytona_api_write`
sandbox creates and fork (`create_sandbox`, `create_sandbox_from_snapshot`,
`create_macos_sandbox`, `create_gpu_sandbox`, `fork_sandbox`) now carry an
idempotency key. Creates in a region group succeed instead of failing with
`IDEMPOTENCY_KEY_REQUIRED`, and an unknown region reports the region error.
`sandbox_create` sends a fresh `Idempotency-Key` header per tool call, never
derived from the name (unlike `daytona sandbox create --name`); it takes no
key, so after a failure that says the sandbox may have been created, call
`sandbox_list` before creating again. `daytona_api_write` uses the body's
`idempotency_key` when it has one (a blank or non-string key is refused) and
otherwise sends a fresh header key per call; when a create or fork may have
taken effect, its error names the key to repeat the call with. A create sent
again without a refused default lifetime uses a key derived from the first.
