**PTY output from the start** — in the TypeScript and Go SDKs, `pty.attach()` /
`PTY.Create` now deliver the terminal's output from its start, including what
it wrote before the connection opened (a short command's whole output, or the
shell's first prompt), which was lost before. A connection the sandbox closes
with an error status (a refused cursor, a slow reader) or that drops now ends
with `ConnectionError` / `ErrConnection` instead of a normal end, in
TypeScript as in Go.
