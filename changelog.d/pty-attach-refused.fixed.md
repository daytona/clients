**PTY attach errors** — in the TypeScript SDK, a refused `attach()` now rejects
with the process's own error, such as `ProcessNotFoundError` for a process that
does not exist, or `UnsupportedOperationError` for one that is not a terminal,
instead of a generic `ConnectionError`.
