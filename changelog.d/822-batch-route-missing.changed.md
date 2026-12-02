**A batched sandbox read that answers 404 is no missing sandbox** — when
`GET /sandboxes/batch-wait` itself answers 404 (an API or a proxy that serves
no batched reads), the waits it read now fail with a 501 `NOT_IMPLEMENTED`
error of source `SDK` (Python and TypeScript `NotSupportedError`, Go
`ErrNotImplemented`), not a not-found: a `delete()` never reports success and
a wait never raises not-found because of it (Python, TypeScript and Go).
