**Interpreter runs wait 15 seconds after an interrupt** — when a run's
`timeout` / `timeoutSeconds` / `Timeout` ends, the SDKs (Python, TypeScript and
Go) interrupt the kernel and now wait up to about 15 seconds, instead of 10,
for the run to stop. The sandbox kills a TypeScript or JavaScript kernel that
ignores an interrupt for 10 seconds, so the run now returns that `signaled`
result rather than `timed_out`. A run interrupted before it reached its kernel
ends at once with `signaled` on sandboxes that support it; on older ones the
SDKs still retry the interrupt for up to 10 seconds.
