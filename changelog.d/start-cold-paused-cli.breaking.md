**CLI sandbox start** — `daytona sandbox start` now cold-boots paused sandboxes
from disk instead of resuming them: saved memory and running processes are discarded.
Use `daytona sandbox resume` on a paused sandbox to preserve memory and processes.
Starting a paused macOS sandbox now also checks for confirmation when a Mac
reservation purchase may be needed: start can buy one when auto-reserve is on
and the organization has no live reservation in the region. Non-interactive
use must give consent with `--yes` (or `DAYTONA_YES=1`).
After sandbox resolution and any Mac purchase
confirmation, start always submits a request: the API decides whether it is allowed,
including conflicts for running or transitioning sandboxes (exit code 6).
The CLI no longer treats running or starting as a local no-op or joins an existing start.
This supersedes the earlier “CLI: `sandbox start` follows the sandbox's state”
and “`start()` during stop or pause” fixes.
