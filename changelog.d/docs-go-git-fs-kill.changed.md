**Go doc comments** — `Git.Pull` says it is fast-forward only, and the git
`Username` / `Password` options say the sandbox uses them only as a pair.
`Git.Clone` warns that a timed-out clone keeps running and leaves its path
behind. `Git.Pull` and `Git.Push` say a timeout ends only the SDK's wait, not
the operation in the sandbox. `UploadOptions.Atomic` says a non-atomic upload
can leave the file truncated, and `KillProcessOptions.Signal` says an
interactive shell ignores `TERM`.
