**`fork()` no longer waits out its whole budget for a source read mid-transition** —
a fork that waits reads its source just before the request and picks the
state to wait for from it, and a read that lagged a start (`queued`,
`creating`, `starting`) used to make the fork wait for `stopped` while it came
up `started`, so the default 60-second wait ran out. A source read while it
moves now counts as the state it moves to: `queued` / `creating` / `starting`
as `started`; `pausing` as `paused`, so a Linux memory fork waits for
`paused` and a disk-only or macOS fork for `stopped`; `stopping` as
`stopped`. A source read as `unknown`, `error`, `destroying` or `destroyed`
waits for the first of `started`, `paused` and `stopped`. Python,
TypeScript and Go.
