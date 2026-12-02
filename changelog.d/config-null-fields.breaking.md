**TypeScript: `null` client configuration fields mean unset, and the fields
are typed `T | null`** — every optional field of `DaytonaConfig` (root and v2)
and of `SandboxEventsConfig` now accepts `null` instead of refusing it with
`BadRequestError`. Per field: `apiKey`, `jwtToken` and `projectId` read their
`DAYTONA_*` variable, as when omitted; `otelEnabled` reads
`DAYTONA_OTEL_ENABLED`; `requestTimeoutSeconds`, `maxResponseBytes`,
`connectionPoolMaxsize`, `otelApi`, `events` and `events.idleCloseSeconds` keep
their defaults; `target` and `organizationId` are unset (no deprecation
warning); `sharedHub` and `events.enabled` keep their default `true`; and
`events.reconcileIntervalSeconds: null` disables the timer. These match
Python's `None`, except `sharedHub` and `events.enabled`, where Python's
`None` reads as false (a private hub, events off). Breaking at compile time
only: code that reads one of these fields into a variable typed
`T | undefined` needs `?? undefined` (or the wider type).
