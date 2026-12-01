**Python project lifecycle defaults** — Read stored and effective project
lifecycle policies with `get_project_lifecycle_policy()` and replace or clear
ephemeral/persistent defaults with `update_project_lifecycle_policy()`, using
login-session authentication on both the async and synchronous clients.
Read the read-only `wake_on_request` field on lifecycle policies and handle
JSON (`wakeOnRequest`), and catch `SandboxWakingError` (`SANDBOX_WAKING`) or
`SandboxStartFailedError` (`SANDBOX_START_FAILED`).
