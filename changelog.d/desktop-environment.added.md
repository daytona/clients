**Desktop environment selection** — computer use `start()` and `restart()`
accept `environment` (`xfce` or `gnome`; Go `ComputerUseStartOptions.Environment`),
kept for later starts; omitted, the last selected environment is reused, or
xfce. GNOME needs a system layer with GNOME, at least 4 vCPUs and 8192 MiB.
Windows and macOS refuse the option. `status()` reports `environment`: the
running desktop's, otherwise the one the next start uses; it is absent on
Windows and macOS and from older sandboxes. A value this release does not know
reads as `unknown`, with the original in TypeScript `rawEnvironment`, Python
`raw_environment` and Go `RawEnvironment`. With an `environment`, `start()` and
`restart()` read the status back and raise `UnsupportedOperationError` when the
desktop runs another environment; a status without one means xfce, the only
environment of sandboxes whose guest predates the selection. A guest that has
resolution selection but not environment selection refuses `environment` with
`UnprocessableEntityError`.
