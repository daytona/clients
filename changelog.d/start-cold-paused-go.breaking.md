**Go SDK sandbox start** — `Sandbox.Start` and `Client.Start` now cold-boot paused
sandboxes from disk, discarding saved memory and restarting processes, just like
stopped sandboxes. Use `Resume` on a paused sandbox to preserve memory and processes.
Start always submits one start request without an initial read. It no longer waits
for an in-progress stop or pause, skips a running sandbox, or joins an existing
start. The API decides whether to accept it; refusals, including conflicts for
running or transitioning sandboxes, return unchanged. `NoWait` returns after
acceptance without any reads; other calls still wait for started.
A cold start that stays stopped or paused waits until its budget expires instead
of reporting stopped as a terminal failure.
