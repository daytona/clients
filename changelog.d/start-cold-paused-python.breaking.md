**Python SDK sandbox start** — `start()` now cold-boots paused sandboxes from disk,
discarding saved memory and running processes, instead of resuming them.
Every call submits start immediately without an initial read, local-state
handling, or joining an existing start; API errors propagate unchanged.
Accepted requests wait for completion with the full timeout budget counted from
acceptance. A target state already held by the events hub is confirmed by a read.
Use `resume()` to preserve paused memory and processes. This applies to synchronous and
asynchronous handles and client calls by handle or id.
