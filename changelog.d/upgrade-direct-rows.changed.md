**Migration guide: direct rows are defined precisely** — `upgrade/MIGRATION.md`
now says what a `direct` row means (the v2 call behaves the same as the 0.x call
and is mechanically writable from it) and shows the v2 call for each one; today
that is only `sendInput` / `send_input` on a PTY handle, which is `writeStdin` /
`write_stdin` on a v2 process handle. The mapping requires that v2 form on
every direct row, and the mapping checks hold it to the SDK sources.
