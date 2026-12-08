**Desktop resolution in status** — computer use `status()` reports the
`resolution` the desktop runs at, or, when it is not running, the one the next
plain start or restart uses (TypeScript and Python `status.resolution`, Go
`ComputerUseStatus.Resolution`); it is absent on macOS, on Windows until the
console is known to support resolution changes, and from older sandboxes.
`start()` and `restart()` with a `resolution` now read back the size the
desktop runs at (from the status, or the first display when the status has
none) and raise `UnsupportedOperationError` when it differs: a sandbox whose
guest predates resolution selection accepts the request and ignores it.
