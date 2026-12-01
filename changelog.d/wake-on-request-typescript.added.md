**TypeScript wake-on-request** — Set `lifecyclePolicy.wakeOnRequest` on
persistent Linux sandbox creation, or `wakeOnRequest` in
`updateLifecyclePolicy()`, so authenticated toolbox, SSH and private-preview
requests start a stopped sandbox or resume a paused one. Enabling it requires a
persistent Linux sandbox and is refused locally when the SDK knows the sandbox
is not one (a snapshot restore's inherited persistence is checked by the API);
`false` is always accepted.
