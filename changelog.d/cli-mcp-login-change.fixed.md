**CLI: `daytona mcp` follows a new sign-in** — when the profile is signed in
again (as another account, or with `login --token`) or logged out while
`daytona mcp` runs, also before its first tool call, the next tool call drops
the sandbox tokens, routes and permissions obtained under the earlier sign-in
(a sandbox token being minted at that moment is not kept or returned either),
and uses the current sign-in with the organization and project the profile
now saves; `--org` and `--project` still apply.
