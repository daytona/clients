**CLI wake-on-request** — Turn on automatic start/resume for persistent Linux
sandboxes (refused locally for any other sandbox) with `sandbox create
--persistent --wake-on-request`, `sandbox create-from-snapshot --wake-on-
request` (persistent snapshots) or `sandbox update --wake-on-
request=true|false`, and as a project default with `project lifecycle set
--persistent-wake-on-request`, which replaces the whole persistent block: pass
the other `--persistent-*` flags you want to keep.
