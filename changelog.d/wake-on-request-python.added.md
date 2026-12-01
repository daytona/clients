**Python wake-on-request** — Set `wake_on_request` on persistent Linux sandbox
creation and `update_lifecycle_policy()`, and as a project default with
`update_project_lifecycle_policy(persistent={"wake_on_request": True, ...})`.
Enabling it requires a persistent Linux sandbox and is refused locally
otherwise; `False` is always accepted.
