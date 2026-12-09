**TypeScript options given as class instances or prototype-based objects
keep every option** — an option defined as an accessor on its class (a
`get persistent()`) or inherited from a prototype was dropped when the SDK
copied the options object: a `networkPolicy` on every `create()` and
`createMacos()`, so a `blockAll` policy given that way was never sent; the
getter options of `create()`, `createFromSnapshot()`, `createMacos()` and
`fork()` when an option such as `name` was `null`; the getter fields of
nested `resources` and volume mounts (also on `createFromBuild()`) when one
of them was `null`; and always on `process.start()` / `run()` / `createSession()`,
`pty.start()`, `session.start()` / `run()`, the computer-use requests,
`fs.uploadFile()`'s `signal` while the body streams, and the options of the
SDK error classes. Every option is now read once through the object,
prototype getters included, as the key check reads it.
