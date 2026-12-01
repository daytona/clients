**`start()` of a starting sandbox** — `start()` on a sandbox that another
caller is already starting or resuming now raises
`SandboxTerminalStateError` when that operation fails and the sandbox
returns to `stopped` or `paused`, once a fresh snapshot from the events
stream confirms it (without the stream, up to one 30-second held read),
instead of waiting out its timeout and raising
`RequestTimeoutError` (Python, TypeScript and Go).
