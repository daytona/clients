**TypeScript handle identity in logs** — `Sandbox`, `ProcessHandle`,
`Session` and `InterpreterContext` have a `toString()`, and `console.log` /
`util.inspect()` show the same text: the handle's identity, with the fields
the Python SDK's `repr()` shows (`Sandbox(id='…', state='started')`,
`ProcessHandle(sandboxId='…', id='…', kind='exec')`,
`Session(sandboxId='…', id='…')`,
`InterpreterContext(sandboxId='…', contextId='…', language='python')`),
instead of `[object Object]`. A sandbox was inspected as
`{ type: 'Sandbox', id: '…' }` before. Neither ever includes a credential;
`toJSON()` is unchanged.
