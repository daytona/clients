**Sandbox waits space out reads of an unchanged state** — the reads that
follow the read after a macOS sandbox was seen reaching `started` now
start 200 ms apart, doubling up to 2 s while the sandbox stays in the same
state and back to 200 ms when it changes, instead of a fixed 200 ms after each
read the server answered at once. A read the server held longer than that is
followed at once. When the events stream is off or unavailable, all other
sandbox waits (a wait for several states, such as `wait(until=[...])` or
`restart()`, included) are read in batches instead (each SDK README's "How
waits work"; a stream that refuses the credential, three times in a row or
with a ticket refused with 401 or 403, is the exception in Python and
TypeScript, which end its waits with that authentication error, while Go
reads them in batches, where the API's own refusal ends them): successive rounds start 1–2 s apart, a wait for one target
state holds its batch request up to 30 s, and a wait for several states is
read at once each round, rather than up to five reads a second while nothing
changes. A batched read that fails transiently is retried no sooner than the
current spacing; a confirming read and the final check's read are never
retried. Python, TypeScript and Go.
