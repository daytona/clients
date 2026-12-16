**An interpreter run queued in a context that ended raises `SESSION_ENDED`** —
when the sandbox ends an explicit interpreter context because its kernel
exited, or the context is deleted, a run that was waiting behind another run
in it now raises `SessionEndedError` (Python and TypeScript) / returns
`ErrSessionEnded` (Go) (410, source `SDK`, with the sandbox's diagnostic)
instead of `KernelUnavailableError` / `ErrKernelUnavailable`. The docs now say
that an explicit context whose kernel exited has ended, and that every later
run in it raises `SESSION_ENDED` until it is deleted and created again;
context-free runs still start a new kernel on the next run.
