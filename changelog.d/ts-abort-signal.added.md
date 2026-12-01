**TypeScript: `signal` on commands, code runs and git remote calls** —
`process.run()` / `sandbox.exec()`, `session.run()`, `ProcessHandle.wait()`
and `logs()`, `interpreter.run()` / `sandbox.runCode()` / `context.run()`,
and `git.clone()` / `pull()` / `push()` take an `AbortSignal`. Aborting it
closes the request in flight and rejects with a `DaytonaError` (499,
`REQUEST_CANCELLED`, source `SDK`, the signal's reason as `cause`); cancelled
file transfers keep throwing `TransferCancelledError`, which carries the same
code. An already aborted signal sends no request,
and a code run waiting behind another in its context leaves the queue without
starting. An aborted isolated code run still tries to delete its context, and once a
code run's `timeoutSeconds` has expired, the SDK's interrupt request finishes
before the call rejects. The command, code or git operation that already
started keeps running in the sandbox, as when a Python task or a Go context is
cancelled (now documented for Python too): `start()` a process and `kill()`
its handle to stop it. `streamLogs()`, which already took a `signal`, now
refuses one that is not an `AbortSignal` with `BadRequestError`.
