**MCP macOS starts check for a live reservation from a paused sandbox too** —
the Daytona MCP's `daytona_api_write` now reads the organization's reservations
before a `start_sandbox` of a paused (or pausing, or stopping) macOS sandbox,
not only a stopped one, and refuses with `PURCHASE_REQUIRED`, sending no start,
when the organization holds no live Mac reservation in the sandbox's region.
The API cold-boots a paused macOS sandbox on start, and that start buys a
reservation under auto-reserve, as `daytona sandbox start` already asks before.
The `daytona_api_write` description and the CLI README's MCP "Safety and
limits" now also say that a macOS sandbox that runs or is paused on a
reservation with auto-renew on keeps that reservation renewing.
