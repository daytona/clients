**Go `ProcessHandle.Attach` signature** — it takes its attach options as a
variadic last parameter (`...*daytona.PTYAttachOptions`), so existing calls
compile unchanged, but a method value or an interface typed with the old
`Attach(context.Context) (*daytona.PTYConnection, error)` signature must be
updated.
