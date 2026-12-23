**`daytona sandbox wait --for running` waits for a queued start** — a wait on
a sandbox whose start is pending in the queue (`start_pending: true`) keeps
waiting instead of exiting 6 on its `stopped` or `paused` status, and a start
that timed out in the queue (`last_error: QUEUE_TIMEOUT`) exits 8.
