**`daytona sandbox list` points at Daytona v0 sandboxes**: when the list finds
no Daytona v2 sandboxes in this project (no `--cursor`, no `--region`, every
region answered, no further page) and the organization still has sandboxes on
Daytona v0, the CLI says so on stderr and names `daytona-v0 sandbox list` and
the API route `GET /migration/v0/sandboxes`. Stdout and the exit code are
unchanged. The check works only with a credential of the organization's
`default` project; it is skipped silently when it fails, never exchanges a
credential, and gives up after a few seconds. `--quiet` hides the note.
