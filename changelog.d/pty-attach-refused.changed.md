**TypeScript PTY attach refusals carry the process's error** — when the sandbox
refuses `handle.attach()` / `pty.attach()`, the call now rejects with the
process's own error where the sandbox reports one, with the original
`ConnectionError` as its `cause`: `ProcessNotFoundError` for a process that
does not exist, `AuthenticationError` or `ForbiddenError` for a refused
credential. Attaching to a session rejects with `UnsupportedOperationError`.
Otherwise the `ConnectionError` stays. Code that caught `ConnectionError` for
these refusals should catch `NotFoundError` (or `DaytonaError`) instead.
