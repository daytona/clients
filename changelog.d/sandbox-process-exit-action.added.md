**Process exit actions** — Python (sync and async), TypeScript and Go delete,
stop or pause a sandbox when one of its processes exits, optionally after a
delay of up to 24 hours: `create_process_exit_action` /
`createProcessExitAction` / `CreateProcessExitAction` arm it from outside the
sandbox with the client's own credential, `get_process_exit_action` /
`getProcessExitAction` / `GetProcessExitAction` read it, and
`cancel_process_exit_action` / `cancelProcessExitAction` /
`CancelProcessExitAction` cancel the armed action before it fires, or only
the one with a given id. A stale id is
`PreconditionFailedError` / `ErrStaleProcessExitAction`
(`STALE_PROCESS_EXIT_ACTION`, 412).
