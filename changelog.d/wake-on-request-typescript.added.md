**TypeScript wake-on-request** — Set `wakeOnRequest` on persistent Linux
sandbox creation and `updateLifecyclePolicy()`, and as a project default in
`updateProjectLifecyclePolicy({ persistent: { ... } })`; that object replaces
the whole persistent block, so pass the current timeouts and actions with it.
Enabling it requires a persistent Linux sandbox and is refused locally
otherwise; `false` is always accepted.
