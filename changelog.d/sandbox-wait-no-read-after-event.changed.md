**One request fewer per lifecycle wait** — when the sandbox events stream
reports the state a wait is waiting for, `wait()`, `start()`, `stop()`,
`pause()`, `resume()` and the create and fork waits now return without
reading the sandbox again, as `delete()` already did (Python, TypeScript and
Go). Terminal events, the final check and the reads without a stream follow
each SDK README's "How waits work". The handle takes an event's state
and error message (an event without one clears the handle's), and keeps
its other fields, `spot_evicted_at` / `spotEvictedAt` / `SpotEvictedAt`, the
lifecycle-policy deadlines and the activity clock included, as of the last
read: call `refresh_data()` / `refreshData()` / `Refresh` to reload them.
A macOS sandbox that `start()`, `resume()`, `create*()` or `fork()` sees reach
`started` is still read once more after the event, while budget remains, for
the boot mode and the reservation, when the handle knows the sandbox is macOS
by then (a handle built from an id alone knows it only once a read during the
wait reported it); a failed read there does not raise and keeps the observed success,
unless the client was closed or the call cancelled. A
terminal event now carries the stream's error message as the raised error's
`reason` in Python and TypeScript, as in Go.
