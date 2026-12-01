**TypeScript on Deno: requests after a bulk read no longer hang** — after
`fs.readMany()`, the next request on the same connection timed out with
`ClientTimeoutError` and the process did not exit after `close()`, because
Deno's `node:https` returned the connection to its keep-alive pool while the
request body was still being sent. On Deno, a file transfer that sends a body
(`readMany()`, the uploads) now closes its connection after the response.
Other runtimes are unchanged.
