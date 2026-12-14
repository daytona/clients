**MCP sandbox creates** — `sandbox_create` and the `daytona_api_write`
sandbox creates and fork (`create_sandbox`, `create_sandbox_from_snapshot`,
`create_macos_sandbox`, `create_gpu_sandbox`, `fork_sandbox`) send an
`Idempotency-Key`, a fresh one per tool call, as `daytona sandbox create` does
per invocation. Creates in a region group now succeed instead of failing with
`IDEMPOTENCY_KEY_REQUIRED`, and an unknown region reports the region error. A
`daytona_api_write` body's own `idempotency_key` is sent as given; without
one, an error after which the sandbox may exist names the key to send back as
`idempotency_key` to get that sandbox instead of a second one.
