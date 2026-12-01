**TypeScript sandbox wake metadata and errors** — Read the read-only
`wakeOnRequest` sandbox lifecycle field (`wake_on_request` in API responses)
and its `wakeOnRequest` handle JSON key. Catch `SandboxWakingError`
(`SANDBOX_WAKING`) when the sandbox is still waking and retry the request, or
`SandboxStartFailedError` (`SANDBOX_START_FAILED`) when the start failed.
