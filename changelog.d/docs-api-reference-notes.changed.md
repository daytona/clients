**API reference notes** — the Python and TypeScript docstrings, and the Go
doc comments where they lacked it, now say: a `git.clone()` timeout ends the
SDK's wait, not the clone, which can keep running and leave its path behind;
`git.pull()` is fast-forward only, with neither `branch` nor `remote` it
follows the checked-out branch's upstream, otherwise it pulls the checked-out
branch from `remote` (default `origin`) and `branch` must name the checked-out
branch; `git.push()` sends `branch` (default: the checked-out branch) to
`remote` (default `origin`); `remote` names a configured remote, not a URL;
the SDK sends the git `username` / `password` options as given, but the
sandbox uses them only as a pair; `history()` returns the whole log in one
page; `reset()` lists its modes; a non-atomic `upload_file()` / `uploadFile()`
can leave the file truncated, and an atomic one raises
`AtomicUploadUnsupportedError` on a filesystem that cannot rename atomically,
with no non-atomic retry; `kill()` notes that an interactive shell ignores
`TERM`; `kill_all()` / `killAll()` / `KillAll` also end a session created
with the tag. The interpreter's `timeout` / `timeoutSeconds` / `Timeout`
covers the whole run: a run whose budget runs out while queued returns
`timed_out` without starting; a setup request that outlives the budget left
raises `ClientTimeoutError`, and an isolated run whose context creation used
up the budget raises `RequestTimeoutError` (both 408, `REQUEST_TIMEOUT`); a
run whose budget runs out while it runs is interrupted and can take about 10
seconds longer (up to about 20 when the interrupt has to be retried). The
READMEs say the same for the pull / push defaults and the interpreter timeout.
