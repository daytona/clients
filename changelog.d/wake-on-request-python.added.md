**Python wake-on-request** — Configure persistent Linux sandbox wake-on-request
on create and lifecycle updates, and as a project default with
`update_project_lifecycle_policy(persistent={"wake_on_request": True, ...})`;
read it on lifecycle policies and handle JSON, and catch `SandboxWakingError` or
`SandboxStartFailedError` for wake failures.
