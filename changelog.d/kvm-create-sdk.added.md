**kvm sandboxes** — `create()` and `create_from_build()` / `createFromBuild()`
take `kvm` (Python `kvm=True`, TypeScript `{ kvm: true }`, Go
`CreateOptions.KVM`) to create a Linux sandbox with nested virtualization: it
boots with `/dev/kvm`, so it can run virtual machines of its own. An unset
`kvm` is left out of the request. `sandbox.kvm` (Go `SandboxInfo.KVM`) reports
the setting: the requested value on the create handle, then what `get()`,
`refresh_data()` / `refreshData()` and list and search items report; a read
that omits it keeps the known value. The organization must have kvm sandboxes
enabled (otherwise `FeatureNotEnabledError`), and a kvm sandbox cannot be
persistent or have volumes, project secrets, a desktop or a network policy.
