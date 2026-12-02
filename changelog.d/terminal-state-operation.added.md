**`SandboxTerminalStateError` names the operation** — the error now carries
`operation` (Python and TypeScript; `Operation` in Go): `start`, `stop`,
`pause`, `resume`, `restart`, `delete` or `wait`, and its message reads
`pause did not complete: sandbox <id> is started` instead of
`sandbox <id> reached terminal state started`, so a failed pause or resume no
longer reads as if the sandbox had reached its target. An error built without
an operation keeps the old message. Python, TypeScript and Go.
