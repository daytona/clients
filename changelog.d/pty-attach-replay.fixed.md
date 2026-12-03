**PTY output from the start** — in the TypeScript and Go SDKs, `pty.attach()` /
`PTY.Create` now deliver the terminal's output from its start, including what
it wrote before the connection opened (a short command's whole output, or the
shell's first prompt), which was lost before. With `keepLogs: 'none'` /
`ProcessKeepLogsNone` the sandbox drops the log when the process ends, so the
output of a process that ends before the connection opens is still not
delivered.
