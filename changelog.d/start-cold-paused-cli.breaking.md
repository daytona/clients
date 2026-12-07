**CLI sandbox start** — `daytona sandbox start` now cold-boots paused sandboxes
from disk instead of resuming them: saved memory is discarded and processes restart.
Use `daytona sandbox resume` on a paused sandbox to preserve memory and processes.
Starting a paused macOS sandbox now also checks for confirmation when a Mac
reservation purchase may be needed.
