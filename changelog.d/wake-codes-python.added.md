**Python sandbox wake metadata and errors** — Read the read-only
`wake_on_request` sandbox lifecycle field and its `wakeOnRequest` handle JSON
key. Catch `SandboxWakingError` (`SANDBOX_WAKING`) when the sandbox is still
waking and retry the request, or `SandboxStartFailedError`
(`SANDBOX_START_FAILED`) when the start failed.
