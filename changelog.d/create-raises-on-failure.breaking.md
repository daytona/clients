**Create fails when the sandbox does** — Previously, an accepted create
returned a handle even when the sandbox failed or disappeared before starting;
it now raises `SandboxTerminalStateError` (Go returns the handle and error).
Catch the error, read `sandbox_id` / `sandboxId` / `SandboxID`, and inspect or
delete the sandbox (a named create keeps returning the same failed sandbox
until it is deleted).
