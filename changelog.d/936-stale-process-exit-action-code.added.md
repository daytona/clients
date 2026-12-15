**`STALE_PROCESS_EXIT_ACTION` error code** — the SDKs recognize the API's
code for cancelling a sandbox process exit action that is no longer the one
armed (HTTP 412). The Python and TypeScript SDKs raise it as
`PreconditionFailedError`, and it is in both SDKs' `codes` catalogs. In Go,
match `ErrStaleProcessExitAction`.
