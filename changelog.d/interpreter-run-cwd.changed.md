**An interpreter run's `cwd` is documented as fixed by its context** — a
context's working directory is set when the context is created
(`create_context(cwd=...)` / `createContext({ cwd })` /
`CreateInterpreterContextOptions.Cwd`, or the first context-free run of a
language, or an isolated run). The sandbox refuses a run whose `cwd` differs
from its context's directory with `UnsupportedOperationError` /
`ErrUnsupportedOperation` (400) instead of ignoring it, and the Python,
TypeScript and Go docs no longer describe `cwd` on a run as a per-run
override. An isolated run now sends its `cwd` only on its throwaway context.
