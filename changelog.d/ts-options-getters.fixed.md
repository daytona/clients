**TypeScript options given as class instances keep their getters** — an
options object whose fields are accessors on its class (a `get persistent()`)
lost them when the SDK copied it: on `create()`, `createFromSnapshot()`,
`createMacos()`, `createFromBuild()` and `fork()` when an option such as
`name` was `null` (and in nested `resources` and volume mounts when one of
their fields was), and always on `process.start()` / `run()` /
`createSession()`, `pty.start()`, `session.start()` / `run()`, the
computer-use requests, `fs.uploadFile()`'s `signal` while the body streams,
and the options of the SDK error classes. Every option is now read once
through the object, prototype getters included, as the key check reads it.
