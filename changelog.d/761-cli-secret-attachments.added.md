**CLI `--file` sandbox secrets as name/variable objects** — a `--file` body for
`sandbox create` / `create-macos` may list a secret as `{"name": "…", "env":
"…"}` (attach the secret under another environment variable) as well as by
name. Each item is checked locally: a name must be a non-blank string; an
object needs a non-blank string `name`, takes an optional `env` (a string or
`null`) and no other keys; a `null` item is refused instead of being sent as an
empty name. `--secret` still attaches by name, and a blank `--secret` is
refused locally, as `sandbox secrets set` already did.
