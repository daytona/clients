**Windows sandboxes** — Python `create_windows()`, TypeScript
`createWindows()` and Go `CreateWindows` create a Windows sandbox from a
Windows image with `POST /sandboxes/windows`, taking the Linux create's options
except volumes, user, desktop, kvm and the CPU selectors; a lifecycle policy's
wake-on-request is Linux only, and the API refuses a network policy's outbound
proxy. The sandbox class and
the search filter gain `"windows"` in the three SDKs (Go
`SandboxClassWindows`), which read it as `"unknown"` before. A lifecycle policy
may pause a persistent Windows sandbox where the organization has Windows pause
enabled, and a waiting `fork()` of a Windows sandbox is sent to the API instead
of being refused locally. Creating one needs Windows access enabled for the
organization (`FeatureNotEnabledError`, Go `ErrFeatureNotEnabled`, otherwise).
