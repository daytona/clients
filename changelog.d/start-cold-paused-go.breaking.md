**Go SDK sandbox start** — `Sandbox.Start` and `Client.Start` now cold-boot paused
sandboxes from disk, discarding saved memory and restarting processes, just like
stopped sandboxes. Use `Resume` on a paused sandbox to preserve memory and processes.
A cold start that stays stopped or paused waits until its budget expires instead
of reporting stopped as a terminal failure.
