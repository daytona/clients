**Sandbox waits space out reads of an unchanged state** — successive status
reads of a sandbox wait now start 200 ms apart, doubling up to 2 s while the
sandbox stays in the same state and back to 200 ms when it changes, instead
of a fixed 200 ms after each read the server answered at once. A read the
server held longer than that is followed at once. A wait whose reads return at
once (a wait for several states, such as `wait(until=[...])` or `restart()`)
now sends one read every 2 seconds instead of up to five a second while nothing
changes, however slow the network. This 200 ms–2 s schedule applies to the
single-sandbox reads that follow the read after a macOS `start()` /
`resume()` target; when the events stream is off or unavailable, sandbox waits
are read in batches every 1–2 s instead (each SDK README's "How waits work").
A read that fails transiently is retried no sooner than the current spacing.
Python, TypeScript and Go.
