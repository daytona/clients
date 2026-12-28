**Waiting for capacity** — the SDKs, the CLI and the MCP tools follow the
platform's queueing contract, where creates, starts, resumes and restarts are
accepted when no runner has room and wait for one. The default wait is one day;
for a create it is one day where the server keeps timed-out creates or converts
the image on the Mac first, otherwise one hour:
a create never placed before its `create_timeout_seconds` now raises the new
`QueueTimeoutError` (Go `*QueueTimeoutError`; a subclass of
`SandboxTerminalStateError`, still caught by code that catches that error, and
also a timeout error), including when a retry with the same idempotency key
replays the timed-out sandbox within the hour; a start, resume or restart
that no runner took in time raises `QueueTimeoutError` with the sandbox back at
rest (`stopped`, or `paused` after a resume) instead of running the wait out;
when the call's own wait runs out first, the timeout says the start is still
waiting and that `stop()` cancels it. A `stop()` that cancels a resume still
waiting for capacity ends at `paused` (memory kept) instead of `stopped`. Image
builds report the new `queued` status
(Go `ImageStatusQueued`, Python and TypeScript `"queued"`), which the
build-queue budget of `create_from_build()` covers like `pending`: code that
switches over image statuses should handle it. A build the server gave up
waiting for (`failed` with `queue_timed_out`) raises `ImageBuildTimeoutError`
with `reason` `queue_timed_out` instead of `ImageBuildFailedError`, from
`create_from_build()` and `images.pull()` alike. CLI: a
create, a start, resume or restart, and an image build or import that timed
out in the queue exit with code 8 (timeout); an image build that timed out
waiting for a builder exited 1 before.
