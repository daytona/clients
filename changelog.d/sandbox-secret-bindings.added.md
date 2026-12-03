**Sandbox secret bindings** — the sandbox secrets read and replacement
(`get_secrets()` / `replace_secrets()`, `getSecrets()` / `replaceSecrets()`, Go
`GetSecrets` / `ReplaceSecrets` / `ReplaceSecretAttachments`) now return
`bindings`: each attached secret with the environment variable it is injected
under (`SandboxSecretBinding`, `name` and `env`), in the order of `secrets`.
Empty when the response carries none. `daytona sandbox secrets get` and `set`
show them as `name:variable`.
