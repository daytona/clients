**`daytona sandbox list` points at Daytona v0 sandboxes**: when an unfiltered
`sandbox list` finds no Daytona v2 sandboxes in this project and the
organization still has sandboxes on Daytona v0, the CLI says so on stderr and
names `daytona-v0 sandbox list` (with the 0.x CLI's Homebrew formula,
`daytonaio/cli/daytona@0`) and the API route `GET /migration/v0/sandboxes`.
Stdout and the exit code are unchanged, and `--quiet` hides the note. The check
works only with a credential of the organization's `default` project; it is
skipped silently when it fails, never exchanges a credential, and gives up
after a few seconds.
