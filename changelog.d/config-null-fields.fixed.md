**TypeScript: `null` client configuration fields mean unset** — every optional
field of `DaytonaConfig` (root and v2) and of `SandboxEventsConfig` now reads
`null` as unset, as Python reads `None`: `apiKey: null` lets `DAYTONA_API_KEY`
apply, `requestTimeoutSeconds`, `connectionPoolMaxsize` and the other fields
take their defaults, `events: null` uses the default events settings, and
`reconcileIntervalSeconds: null` disables the timer. They were refused with
`BadRequestError` before (and a `target: null` emitted the deprecation
warning). The declared types accept `null`.
