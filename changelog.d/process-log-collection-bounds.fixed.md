**Process log collection ends** — once a process has ended, `run()`,
`session.run()` and `interpreter.run()` / `run_code()` / `runCode()` in Python
and TypeScript, Go's `Exec`, `ExecArgs`, `Run`, `RunArgs` and `Session.Run`
without writers and `RunCode` without writers or callbacks, and the CLI's
paged read after repeated drops of a `sandbox exec` / `session run` log stream
read the log a page at a time until it ends. That read now also ends at a
position it has already read, and stops at 4,096 pages or 256 MiB of frame
data, far above what a sandbox keeps of one process's log: past either the
SDKs raise `PayloadTooLargeError` (Go `ErrPayloadTooLarge`, code
`PAYLOAD_TOO_LARGE`) and the CLI fails with exit 1, with a hint naming the
position to read on from, instead of returning the output as complete. A
timed-out run still reads at most eight pages. Go runs with writers or
callbacks and the CLI's log stream give a stream 10 seconds to finish once
the process has ended, then read the rest by pages with the same limits, so
output a background child writes more than 10 seconds after the process
ended is no longer waited for; the CLI no longer resumes a dropped stream
after the end. `sandbox cp` keeps no
byte limit on the archives it reads. A PTY connection reading the log of a
process that ended before it opened stops at the same limits with the same
error.
