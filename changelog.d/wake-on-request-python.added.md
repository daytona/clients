**Python wake-on-request** — Set `lifecycle_policy={"wake_on_request": True}` on
persistent Linux sandbox creation, or `wake_on_request=` in
`update_lifecycle_policy()`, so authenticated toolbox, SSH and private-preview
requests start a stopped sandbox or resume a paused one. Enabling it requires a
persistent Linux sandbox and is refused locally when the SDK knows the sandbox
is not one (a snapshot restore's inherited persistence is checked by the API);
`False` is always accepted.
