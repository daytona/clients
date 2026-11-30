**Process waits skip the extra record read after a held round** — a process
wait (`wait()`, `run()`, `exec()`, `session.run()`) that outlasts a 30-second
round used to read the process record after every round that ended
`timed_out`, to tell an expired round from the process's own execution
timeout. For a process with no execution timeout (its create response or an
earlier record shows none), a round the sandbox held is now taken as an
expired round with no record read, halving the requests of a long wait. The
round that spends the wait's budget is still followed by the record read.
Python, TypeScript and Go.
