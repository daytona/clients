**Python SDK sandbox start** — `start()` now cold-boots paused sandboxes from disk,
discarding saved memory and running processes, instead of resuming them.
Every call submits start immediately without an initial read, local-state
handling, or joining an existing start; API errors propagate unchanged.
Starting a running sandbox now raises `ConflictError` instead of silently
returning; catch it or check `sandbox.state` before calling `start()`.
Accepted requests wait for completion with the full timeout budget counted from
acceptance. A `started` state already held by the events stream, which may
predate the request, counts only once the snapshot of a fresh subscribe or a live event
shows it.
Use `resume()` to preserve paused memory and processes. This applies to synchronous and
asynchronous handles and client calls by handle or id.
This supersedes the earlier “`start()` of a starting sandbox” and
“`start()` during stop or pause” fixes.
