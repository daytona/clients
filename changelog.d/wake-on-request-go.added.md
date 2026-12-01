**Go SDK wake-on-request** — Set `LifecyclePolicyOptions.WakeOnRequest` (the
create options' `LifecyclePolicy`) on persistent Linux sandbox creation and in
`UpdateLifecyclePolicy`, so authenticated toolbox, SSH and private-preview
requests start a stopped sandbox or resume a paused one. Enabling it requires a
persistent Linux sandbox and is refused locally when the SDK knows the sandbox
is not one (a snapshot restore's inherited persistence is checked by the API);
`false` is always accepted.
