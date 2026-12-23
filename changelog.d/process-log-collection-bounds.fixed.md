**Process log collection ends** — once a process has ended, `run()`,
`session.run()` and `interpreter.run()` / `run_code()` / `runCode()` in Python
and TypeScript, Go's `Exec`, `Run`, `Session.Run` and `RunCode`, and the CLI's
paged read after a dropped `sandbox exec` / `session run` log stream read the
log a page at a time until it ends. That read now also ends at a position it
has already read, and stops at 4,096 pages or 256 MiB of output, far above what
a sandbox keeps of one process's log: past either the SDKs raise
`PayloadTooLargeError` (Go `ErrPayloadTooLarge`, code `PAYLOAD_TOO_LARGE`) and
the CLI fails with exit 1, naming the position to read on from, instead of
returning part of the output. A PTY connection reading the log of a process
that ended before it opened stops at the same page count with the same error.
