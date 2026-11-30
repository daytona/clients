**Process waits skip the extra record read after a held round** — a process
wait (`wait()`, `run()`, `exec()`, `session.run()`) that outlasts a 30-second
round used to read the process record after every round that ended
`timed_out`, to tell an expired round from the process's own execution
timeout. For a process with no execution timeout (its create response, the
handle's `get()`, or an earlier record shows none), a round that answers a
bare `timed_out` (no exit code, no signal) is now taken as the expired round
with no record read, halving the requests of a long wait. The round that
spends the wait's budget, or is answered after it ran out, is still followed
by the record read. Python, TypeScript and Go.
