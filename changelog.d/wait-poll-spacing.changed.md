**Sandbox waits space out reads of an unchanged state** — the reads that
follow the read after a macOS `start()` / `resume()` observed its target now
start 200 ms apart, doubling up to 2 s while the sandbox stays in the same
state and back to 200 ms when it changes, instead of a fixed 200 ms after each
read the server answered at once. A read the server held longer than that is
followed at once. When the events stream is off or unavailable, every other
sandbox wait (a wait for several states, such as `wait(until=[...])` or
`restart()`, included) is read in batches every 1–2 s instead (each SDK
README's "How waits work"), rather than up to five reads a second while
nothing changes. A read that fails transiently is retried no sooner than the
current spacing. Python, TypeScript and Go.
