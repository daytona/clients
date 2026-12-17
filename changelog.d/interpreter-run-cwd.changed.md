**Interpreter run `cwd` is fixed by its context** — the sandbox now refuses a
code run whose `cwd` differs from its context's working directory with
`UnsupportedOperationError` / `ErrUnsupportedOperation` (400), where it used to
ignore that `cwd` and run in the context's directory; this applies whichever
SDK version sends the run. A context's directory is set when the context is
created (`create_context(cwd=...)` / `createContext({ cwd })` /
`CreateInterpreterContextOptions.Cwd`, the language's first context-free run,
or an isolated run). The Python, TypeScript and Go docs no longer describe
`cwd` on a run as a per-run override, and an isolated run now sends its `cwd`
only on its throwaway context.
