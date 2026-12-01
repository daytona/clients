**Python wake-on-request** — Set `wake_on_request` on persistent Linux sandbox
creation and `update_lifecycle_policy()`, and as a project default in
`update_project_lifecycle_policy(persistent={...})`; that dict replaces the
whole persistent block, so pass the current timeouts and actions with it.
Enabling it requires a persistent Linux sandbox and is refused locally
otherwise; `False` is always accepted.
