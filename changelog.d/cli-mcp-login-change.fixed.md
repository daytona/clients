**CLI: `daytona mcp` follows a new sign-in** — when the profile is signed in
again or logged out while `daytona mcp` runs, the next tool call drops the
sandbox tokens, routes and permissions obtained under the earlier sign-in
(a sandbox token being minted at that moment is not kept either) and uses the
current sign-in.
