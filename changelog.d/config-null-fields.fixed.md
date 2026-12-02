**TypeScript: `null` client configuration fields mean unset** — every optional
field of `DaytonaConfig` (root and v2) and of `SandboxEventsConfig` now reads
`null` as unset, as Python reads `None`: `apiKey: null` lets `DAYTONA_API_KEY`
apply, `requestTimeoutSeconds`, `connectionPoolMaxsize` and the other fields
take their defaults, `events: null` uses the default events settings, and
`reconcileIntervalSeconds: null` disables the timer (`sharedHub` and
`events.enabled` already read `null` as their default). They were refused with
`BadRequestError` before (and a `target: null` emitted the deprecation
warning). The declared types accept `null`.
Since the fields are now typed `T | null`, code that reads one into a variable
typed `T | undefined` needs `?? undefined` (or the wider type).
