**API reference notes** — the Python and TypeScript docstrings now carry
what their READMEs already said: `git.clone()` warns that a timed-out clone
keeps running and leaves its path behind; `git.pull()` is fast-forward only;
the SDK sends the git `username` / `password` options as given, but the
sandbox uses them only as a pair; `remote`
names a configured remote, not a URL; `history()` returns the whole log in one
page; `reset()` lists its modes; `upload_file()` / `uploadFile()` say a
non-atomic upload can leave the file truncated and an atomic one is refused
with `AtomicUploadUnsupportedError` where the filesystem cannot rename
atomically; `kill()` says an interactive
shell ignores `TERM`; `kill_all()` / `killAll()` say a tagged session ends
too; and the interpreter's `timeout` / `timeoutSeconds` say a run can take
about 10 seconds longer while the kernel is interrupted (a run whose budget
runs out while queued returns `timed_out` without starting; the READMEs say
so too). The Go `RunCode`
timeout and `Process.KillAll` doc comments say the same. The READMEs, the
docstrings and the Go `GitCredentialOptions` comments now say which branch
and remote `pull()` and `push()` use when they are omitted: `pull()` with
neither follows the checked-out branch's upstream, otherwise the remote
defaults to `origin`; `push()` sends the checked-out branch to `origin`.
