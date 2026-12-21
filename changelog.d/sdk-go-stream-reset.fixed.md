**Go SDK reads survive an HTTP/2 stream reset** — a plain read in the Go SDK
(a GET such as `Images.Get`, including the image read that `Images.Build`,
`BuildFromContext` and `CreateFromBuild` make after the build is accepted) is
sent again when the server resets its HTTP/2 stream with `INTERNAL_ERROR` or
`REFUSED_STREAM`, at most three reads within one request timeout. Before, the
reset was returned as `stream error: …; INTERNAL_ERROR; received from peer`,
and a build that had been accepted returned that error instead of its image.
A page of a `ListAll` walk keeps at most three reads in all. Requests that
change something are never sent again. The Python SDK, and the TypeScript SDK
on Node.js, Bun and Deno, use HTTP/1.1, which has no stream resets.
