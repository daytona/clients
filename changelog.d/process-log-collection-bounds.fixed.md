**Process log collection ends** — once a process has ended, `run()`,
`session.run()` and `interpreter.run()` / `run_code()` / `runCode()` in Python
and TypeScript, Go's `Exec`, `Run` and `Session.Run` without writers and
`RunCode` without writers or callbacks, and the CLI's paged read after
repeated drops of a `sandbox exec` / `session run` log stream read the log a
page at a time until it ends. That read now also ends at a position it has
already read, and stops at 4,096 pages or 256 MiB of frame data, far above
what a sandbox keeps of one process's log: past either the SDKs raise
`PayloadTooLargeError` (Go `ErrPayloadTooLarge`, code `PAYLOAD_TOO_LARGE`) and
the CLI fails with exit 1, with a hint naming the position to read on from,
instead of returning part of the output. A timed-out run still reads at most
eight pages. Go runs with writers or callbacks, which follow a stream, apply
the same bound once the process has ended. A PTY connection reading the log
of a process that ended before it opened stops at the same limits with the
same error, and the CLI no longer resumes a dropped log stream of a process
that had already ended: it reads the rest by pages.
