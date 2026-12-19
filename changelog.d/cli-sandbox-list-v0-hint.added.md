**`daytona sandbox list` points at Daytona v0 sandboxes**: when the list is
empty (no `--cursor`, no `--region`) and the organization still has sandboxes
on Daytona v0, the CLI says so on stderr and names `daytona-v0 sandbox list`
and `GET /migration/v0/sandboxes`. Stdout and the exit code are unchanged; the
check is skipped silently when it fails (for example with a credential of a
project other than the organization's `default` project) and gives up after a
few seconds. Its help now says it lists Daytona v2 sandboxes.
