**Sandbox waits space out reads of an unchanged state** — a read the server
answers at once (every read of a wait for several states, such as
`wait(until=[...])` or `restart()`, and a held read that returns early) is
now followed by 200 ms, doubling up to 2 s while the sandbox stays in the same
state, instead of a fixed 200 ms. A wait for a state that is slow to come
sends one read every 2 seconds instead of five a second; the read after a
change still follows within 200 ms. This applies when the events stream is
off or unavailable and in the final reads of a wait's budget. Python,
TypeScript and Go.
