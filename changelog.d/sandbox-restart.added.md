**Restart a sandbox** — `sandbox.restart()` and the client's `restart(sandbox)`
(Python `timeout=`, TypeScript `{ timeoutSeconds }`), Go `Sandbox.Restart` /
`Client.Restart` and `daytona sandbox restart <id>` stop a running persistent
Linux or Windows sandbox, keeping its disk (not its running processes or
memory), start it again and wait until it is started. The wait budget counts
from the restart's acceptance: 60 seconds by default in the SDKs (`0` for no
deadline in Python and TypeScript, which have no no-wait form; Go
`LifecycleWaitOptions{Timeout: NoWait}` returns once accepted and `WaitForever`
waits with no deadline), and the CLI's `--timeout` (default 10 minutes) or
`--no-wait`. The wait counts `started` only after it has seen the sandbox leave
it, so the `started` before the restart never ends it. A target state the
events stream reports during the wait ends a step with no read; a terminal
state it reports is confirmed by a fresh snapshot from the stream, except
`destroyed`; and a state the stream already held when a step began counts only
once a fresh snapshot shows it, except a held `destroyed`. `error`, `destroying` or `destroyed`, and a return to
`stopped` or `paused` once the wait has seen the start begin, raise
`SandboxTerminalStateError` (Go `*SandboxTerminalStateError`; the CLI exits
with code 6). The wait runs out when the start after the stop is refused, or
fails before the wait sees it begin, and the sandbox stays `stopped`, and when
the sandbox stops and starts again between two of the wait's observations
(reads or events); reads are not always in order, so a read that shows a start
state before the stop can let the `started` before the restart end the wait.
Refusals: a sandbox class that cannot restart raises
`NotSupportedForClassError` (Go `ErrNotSupportedForClass`), one that is not
persistent or not running `ConflictError` (Go `ErrConflict`), a suspended
organization `OrgSuspendedError` (Go `ErrOrgSuspended`), and a project at its
monthly budget `ProjectBudgetExceededError` (Go `ErrProjectBudgetExceeded`);
the CLI exits with code 6 for the 409 refusals.
