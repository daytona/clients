**Sandbox waits space out reads of an unchanged state** — a status read the
server answers at once (every read of a wait for several states, such as
`wait(until=[...])` or `restart()`, and a held read that returns early) is
now followed by 200 ms, doubling up to 2 s while the sandbox stays in the same
state, instead of a fixed 200 ms; a change, or a read the server held, brings
it back to 200 ms. A wait whose reads return at once now sends one read every
2 seconds instead of five a second while nothing changes. This applies when
the events stream is off or unavailable and in the final reads of a wait's
budget, and a failed read is retried no sooner than the current spacing.
Python, TypeScript and Go.
