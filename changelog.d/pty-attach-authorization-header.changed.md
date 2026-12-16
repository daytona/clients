**PTY attach sends its credential in a header** — `daytona sandbox process
attach` and `daytona sandbox exec` with a terminal, and the TypeScript SDK's
`attach()` in Node.js, Bun and Deno 2.5 or later, send the sandbox access token
in the `Authorization` header of the WebSocket upgrade instead of the
`daytona_token` URL parameter. In browsers, where a WebSocket cannot send
headers, the TypeScript SDK puts a sandbox access token minted for that one
connection (process access only, valid for 60 seconds) in the URL, and throws
`UnsupportedOperationError` instead of putting an API key there. The Python and
Go SDKs already sent the header.
