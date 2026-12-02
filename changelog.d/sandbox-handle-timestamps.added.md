**Sandbox handle timestamps** — handles expose `created_at`, `updated_at`,
`started_at` and `stopped_at` (Python, timezone-aware `datetime`s) and
`createdAt`, `updatedAt`, `startedAt` and `stoppedAt` (TypeScript, RFC 3339
strings), and `to_json()` / `toJSON()` / Go's `ToJSON()` write them as the
server's strings. They are as of the handle's last read: a lifecycle wait
decided by a sandbox-state event does not refresh them (`refresh_data()` /
`refreshData()` / `Refresh` does).
