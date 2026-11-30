**Go doc comments** — `Git.Pull` says it is fast-forward only, the git
`Username` / `Password` options say the sandbox uses them only as a pair,
`Git.Clone` warns that a timed-out clone keeps running and leaves its path
behind (and `Pull` / `Push` that a timeout ends only the SDK's wait), `UploadOptions.Atomic` says a non-atomic upload can leave the file
truncated, and `KillProcessOptions.Signal` says an interactive shell ignores
`TERM`. Only documentation changed.
