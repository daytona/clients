**Interpreter runs wait 15 seconds after an interrupt** — when a run's
`timeout` / `timeoutSeconds` / `Timeout` ends, the SDKs (Python, TypeScript and
Go) interrupt the kernel and now wait up to about 15 seconds, instead of 10,
for the run to stop. The sandbox kills a TypeScript or JavaScript kernel that
ignores an interrupt for 10 seconds, so such a run now normally returns that
`signaled` result rather than `timed_out`; it can still return `timed_out` when
the sandbox is slow to clean up the killed kernel. A run already submitted to
the sandbox and interrupted before it reached its kernel ends at once with
`signaled` on sandboxes that support it; on older ones the SDKs still retry the
interrupt for up to 10 seconds first, so a run can end up to about 25 seconds
after its timeout (about 15 seconds otherwise).
