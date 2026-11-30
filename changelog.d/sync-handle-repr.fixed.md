**Python sync handle reprs** — `repr()` of a synchronous `Sandbox`,
`ProcessHandle`, `Session` and `InterpreterContext` now shows the handle's
identity under its own class name (`Sandbox(id='…', state='started')`,
`ProcessHandle(sandbox_id='…', id='…', kind='exec')`) instead of the wrapped
async object (`Sandbox(<daytona.v2.sandbox.AsyncSandbox object at 0x…>)`,
`ProcessHandle(AsyncProcessHandle(…))`). `AsyncSandbox` gains the matching
`AsyncSandbox(id='…', state='…')` repr.
