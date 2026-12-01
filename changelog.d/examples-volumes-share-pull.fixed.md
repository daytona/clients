**Shared-volume example** — `volumes_share.py` and `volumes_share.ts` no longer
sleep a fixed time and expect another sandbox to see the writes on its own: a
running sandbox calls `sandbox.volumes.pull()` until the data is there, a
writer is deleted only after another sandbox has seen its write, and a sandbox
created after the writers were deleted pulls until it sees both.
`EXAMPLE_SYNC_TIMEOUT_SECONDS` and `EXAMPLE_POLL_SECONDS` replace
`EXAMPLE_SYNC_WAIT_SECONDS`.
