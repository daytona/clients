**TypeScript wake-on-request** — Configure `wakeOnRequest` on persistent Linux
sandbox creation and lifecycle updates, and as a project default with
`updateProjectLifecyclePolicy({ persistent: { wakeOnRequest: true } })`; read it
on lifecycle metadata and handle JSON, and catch `SandboxWakingError` /
`SandboxStartFailedError` for wake-related request failures.
