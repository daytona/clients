**Registry credentials service** — `registries` on the client (Python
`d.v2.registries`, TypeScript `daytona.v2.registries`, Go
`client.Registries()`) lists, reads, sets and deletes the project's
container-registry credentials, as the CLI's `registry` commands do. Passwords
are write-only: only metadata (host, kind, username, description, timestamps)
is returned, and Go's `SetRegistryOptions` redacts the password when printed.
`set` requires a password for every kind but `ecr_role`, and an omitted kind or
description keeps the stored one, read first.
