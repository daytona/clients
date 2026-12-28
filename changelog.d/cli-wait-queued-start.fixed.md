**`daytona sandbox wait --for running` waits for a queued start** — a wait on
a sandbox whose start, resume or restart is pending in the queue
(`start_pending: true`) keeps waiting instead of exiting 6 on its `stopped`
status, and one that timed out in the queue (`last_error: QUEUE_TIMEOUT`)
exits 8.
