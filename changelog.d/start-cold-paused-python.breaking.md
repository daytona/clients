**Python SDK sandbox start** — `start()` now cold-boots paused sandboxes from disk,
discarding saved memory and restarting processes, instead of resuming them.
Use `resume()` to preserve paused memory. This applies to synchronous and
asynchronous handles and client calls by handle or id.
