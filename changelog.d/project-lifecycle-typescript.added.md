**TypeScript project lifecycle defaults** — Read and replace ephemeral and
persistent defaults with `getProjectLifecyclePolicy` and
`updateProjectLifecyclePolicy` using login-session authentication, with effective
policies and forward-compatible timeout-source metadata. Expose the read-only
`wakeOnRequest` field on sandbox lifecycle metadata, handle JSON and project
policies, and catch `SandboxWakingError` (`SANDBOX_WAKING`) or
`SandboxStartFailedError` (`SANDBOX_START_FAILED`).
