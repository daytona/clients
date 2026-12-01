**Go SDK wake-on-request** — Set `WakeOnRequest` on persistent Linux sandbox
creation, `UpdateLifecyclePolicy`, and project persistent defaults
(`PersistentLifecycleDefaultsUpdate.WakeOnRequest`; that update replaces the
whole persistent block, so pass the current timeouts and actions with it).
Enabling it requires a persistent Linux sandbox and is refused locally
otherwise; `false` is always accepted. The value reads back on
`Info().LifecyclePolicy.WakeOnRequest` and in `Sandbox.ToJSON()`
(`SandboxHandleJSON`) as `lifecyclePolicy.wakeOnRequest`.
