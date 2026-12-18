**`daytona sandbox exit-action`** — `create <sandbox> --pid N --action
delete|stop|pause [--delay 30s]` deletes, stops or pauses a sandbox when the
process exits; `get` shows the armed action and `cancel` cancels it before it
fires (`--if-match <id>` cancels only that action).
