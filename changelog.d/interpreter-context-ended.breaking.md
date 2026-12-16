**An interpreter run that did not run because of its context raises the
context's error, not `KernelUnavailableError`** — the sandbox ends a code run
`failed`, with only a diagnostic, in more cases than a kernel that could not be
installed or started. The SDKs (Python, TypeScript, Go) now read that
diagnostic: a run that was waiting in an explicit context that ended (its
kernel exited, or the context was deleted) raises `SessionEndedError` /
`ErrSessionEnded` (410), and a context-free run whose `cwd` or `env` differs
from the language's shared context, which a concurrent run created first,
raises `UnsupportedOperationError` / `ErrUnsupportedOperation` (400). Both
carry the sandbox's diagnostic and have source `SDK`. Before, all of these
raised `KernelUnavailableError` / `ErrKernelUnavailable` (503). Code that
catches `KernelUnavailableError` or `ServiceUnavailableError` for these cases
no longer catches them: catch `SessionEndedError` / `UnsupportedOperationError`
instead. The docs now say that an explicit context whose kernel exited has
ended and that every later run in it raises `SESSION_ENDED` until it is deleted
and created again; context-free runs still start a new kernel on the next run.
