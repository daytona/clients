**`.v0` async PTY waits take a timeout** — with the 0.234.1 bundle, Python's
`.v0` `AsyncPtyHandle.wait()` takes `timeout` and raises
`DaytonaTimeoutError` when the process has not exited in time; the session
stays connected.
