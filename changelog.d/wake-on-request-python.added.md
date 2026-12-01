**Python wake-on-request** — Set `wake_on_request` on persistent Linux sandbox
creation and `update_lifecycle_policy()`, so authenticated traffic starts a
stopped sandbox or resumes a paused one. Enabling it requires a persistent Linux
sandbox and is refused locally otherwise; `False` is always accepted.
