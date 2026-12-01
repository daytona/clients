**TypeScript: `signal` on commands, code runs and git remote calls** —
`process.run()` / `sandbox.exec()`, `session.run()`, `ProcessHandle.wait()`
and `logs()`, `interpreter.run()` / `sandbox.runCode()` / `context.run()`,
and `git.clone()` / `pull()` / `push()` take an `AbortSignal`. Aborting it
closes the request in flight, sends nothing more, and rejects with the
signal's reason (an `AbortError` for a plain `abort()` or a reason that is
not an `Error`); an already aborted signal sends no request, and a code run
waiting behind another in its context leaves the queue without starting.
`streamLogs()`, which already took a `signal`, now checks it the same way
and rejects with its reason too. The command, code or git operation that
already started keeps running in the sandbox, as when a Python task or a Go
context is cancelled (now documented for Python too): `start()` a process
and `kill()` its handle to stop it.
