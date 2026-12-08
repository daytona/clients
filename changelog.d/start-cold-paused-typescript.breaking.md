**TypeScript SDK sandbox start** — `sandbox.start()` and
`daytona.v2.start(sandboxOrId)` now cold-boot paused sandboxes from disk, discarding
saved memory and running processes, just as they do for stopped sandboxes.
Use `resume()` to restore a paused sandbox's memory and running processes instead;
its behavior is unchanged.
Start always submits one request immediately, without an initial read, waiting
out a stop or pause, skipping a running sandbox or joining an existing start.
The API decides whether running or transitioning sandboxes can start (currently
a conflict); its typed errors propagate unchanged. Accepted starts still wait
for `started` with the full timeout budget beginning after request acceptance.
This supersedes the earlier “`start()` of a starting sandbox” and
“`start()` during stop or pause” fixes.
