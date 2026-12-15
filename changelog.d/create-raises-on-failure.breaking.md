**Create fails when the sandbox does** — Previously, an accepted create
returned a handle even when the sandbox failed before it started, or
disappeared during the accepted create wait; it now raises
`SandboxTerminalStateError` (Go returns the handle and error).
Catch the error, read `sandbox_id` / `sandboxId` / `SandboxID`, and inspect or
delete the sandbox. Repeating the same named create request (same options)
at the same regional API endpoint keeps returning the same failed sandbox
until it is deleted; changed options give 409, and an explicit idempotency
key wins over the name-derived key.
