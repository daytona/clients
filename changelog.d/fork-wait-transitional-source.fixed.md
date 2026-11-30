**`fork()` no longer waits out its whole budget for a source read mid-transition** —
the fork's wait target comes from a read of the source taken just before the
request, and a read that lagged a start (`queued`, `creating`, `starting`) used
to make the fork wait for `stopped` while it came up `started`, so the default
60-second wait ran out. A source read while it moves now counts as the state it
moves to (`started`, `paused` or `stopped`), the state the API forks it from,
and any other source state waits for the first of the three. Python,
TypeScript and Go.
