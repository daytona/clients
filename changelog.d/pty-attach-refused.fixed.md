**PTY attach errors** — in the TypeScript SDK, a refused `attach()` now rejects
with the process's own error, such as `ProcessNotFoundError` for a process that
does not exist, or `UnsupportedOperationError` for a session, which cannot be
attached to, instead of a generic `ConnectionError` (kept as the error's
`cause`).
