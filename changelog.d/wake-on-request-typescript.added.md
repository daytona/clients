**TypeScript wake-on-request** — Set `wakeOnRequest` on persistent Linux
sandbox creation and `updateLifecyclePolicy()`, and as a project default with
`updateProjectLifecyclePolicy({ persistent: { wakeOnRequest: true } })`.
Enabling it requires a persistent Linux sandbox and is refused locally
otherwise; `false` is always accepted.
