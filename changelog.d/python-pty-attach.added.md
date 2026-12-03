**Python PTY attach** — the Python SDK connects to a PTY's terminal, as the
TypeScript and Go SDKs do: `sandbox.pty.attach(...)` takes the arguments of
`pty.start()`, starts the PTY and returns a `PtyConnection` (`AsyncPtyConnection`
on `AsyncDaytona`) that delivers the terminal's output from its start (with
`keep_logs="none"` the sandbox drops the log when the process ends, so the
output of one that ends before the connection opens is not delivered), and
`handle.attach()` connects to a running PTY, with live output only unless
`cursor=` names a log position to replay from. `read()` returns the next output
bytes (`b""` once the terminal closes, and iterating the connection yields
them), `write()` sends input, `resize()` resizes the terminal and `close()` (or
leaving `with` / `async with`) disconnects without stopping the process. A
lost connection or a refused cursor raises `ConnectionError` from the read; a
`write()` after the connection has ended raises `ConnectionError` without
sending (`ClientClosedError` once the client is closed); a refused attach
raises the process's own error (`ProcessNotFoundError` for a process that does
not exist).
