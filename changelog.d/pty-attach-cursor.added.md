**PTY attach cursor** — `handle.attach({ cursor })` (TypeScript) and
`handle.Attach(ctx, &PTYAttachOptions{Cursor: …})` (Go) replay a running
terminal's output after a log cursor before live output. Without a cursor,
attaching stays live-only.
