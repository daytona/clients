**Go sandbox wake metadata and errors** — Read the read-only
`LifecyclePolicy.WakeOnRequest` field (`wake_on_request` in API responses)
and its `wakeOnRequest` handle JSON key. Match `ErrSandboxWaking`
(`SANDBOX_WAKING`) when the sandbox is still waking and retry the request, or
`ErrSandboxStartFailed` (`SANDBOX_START_FAILED`) when the start failed.
