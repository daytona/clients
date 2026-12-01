**Registry credentials service** — `registries` on the client (Python
`d.v2.registries`, TypeScript `daytona.v2.registries`, Go
`client.Registries()`) lists, reads, sets and deletes the project's
container-registry credentials, as the CLI's `registry` commands do. Passwords
are write-only: only metadata (host, kind, username, description, timestamps)
is returned, and Go's `SetRegistryOptions` redacts the password when printed,
logged or JSON-encoded. `set` replaces the whole credential in one request:
`kind` is required, and a password for every kind but `ecr_role`.
