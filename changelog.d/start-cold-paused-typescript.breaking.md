**TypeScript SDK sandbox start** — `sandbox.start()` and
`daytona.v2.start(sandboxOrId)` now cold-boot paused sandboxes from disk, discarding
saved memory and restarting processes, just as they do for stopped sandboxes.
Use `resume()` to restore a paused sandbox's memory instead; its behavior is unchanged.
