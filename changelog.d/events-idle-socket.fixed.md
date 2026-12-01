**Idle events socket stays open (Python)** — a wait that ended (for example
by timing out) while the events socket waited for a frame no longer closes
the socket a few seconds later. With the default `idle_close=None` the socket
now stays open between waits, so spaced waits reuse it instead of requesting a
new events ticket each time; a configured `idle_close` counts from the moment
the last wait left. Many processes that share one credential can set
`idle_close` to stay under the server's per-credential socket limit.
