**Python SDK sandbox start** — `start()` now cold-boots paused sandboxes from disk,
discarding saved memory and restarting processes, instead of resuming them.
Every call submits start immediately without an initial read, local-state
handling, or joining an existing start; API errors propagate unchanged.
Accepted requests still wait for completion within the original timeout budget.
Use `resume()` to preserve paused memory. This applies to synchronous and
asynchronous handles and client calls by handle or id.
