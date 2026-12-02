**PTY output from the start** — in the TypeScript and Go SDKs, `pty.attach()` /
`PTY.Create` now deliver the terminal's output from its start, including what
it wrote before the connection opened (a short command's whole output, or the
shell's first prompt), which was lost before. In TypeScript, a connection the
sandbox closes with an error status (a refused cursor, a slow reader) or that
drops now ends `readable` with `ConnectionError` instead of a normal end, as Go
already did.
