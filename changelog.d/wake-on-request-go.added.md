**Go SDK wake-on-request** — Set `LifecyclePolicyOptions.WakeOnRequest` on
persistent Linux sandbox creation and `UpdateLifecyclePolicy`, so authenticated
traffic starts a stopped sandbox or resumes a paused one. Enabling it requires a
persistent Linux sandbox and is refused locally otherwise; `false` is always
accepted.
