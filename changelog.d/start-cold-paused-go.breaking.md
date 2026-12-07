**Go SDK sandbox start** — `Sandbox.Start` and `Client.Start` now cold-boot paused
sandboxes from disk, discarding saved memory and running processes, just like
stopped sandboxes. Use `Resume` on a paused sandbox to preserve memory and processes.
Start always submits one start request without an initial read. It no longer waits
for an in-progress stop or pause, skips a running sandbox, or joins an existing
start. The API decides whether to accept it; refusals, including conflicts for
running or transitioning sandboxes, return unchanged. `NoWait` returns after
acceptance without any reads; other calls still wait for started, where a
started state already held by the events stream, which may predate the
request, counts only once the snapshot of a fresh subscribe or a live event shows it. The wait
budget starts at acceptance.
An accepted cold start with a finite wait budget that stays stopped or paused
waits until that budget expires instead of reporting either as a terminal failure.
This supersedes the earlier “`start()` of a starting sandbox” and
“`start()` during stop or pause” fixes.
