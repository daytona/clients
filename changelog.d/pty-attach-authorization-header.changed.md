**PTY attach sends its credential in a header** — `daytona sandbox process
attach` and `daytona sandbox exec` with a terminal, and the TypeScript SDK's
`attach()` in Node.js, Bun and Deno 2.5 or later, send the sandbox access token
in the `Authorization` header of the WebSocket upgrade instead of the
`daytona_token` URL parameter. In browsers, where a WebSocket cannot send
headers, the TypeScript SDK puts only a sandbox access token whose lifetime is
at most 300 seconds in the URL: one it mints for that connection (process access
only, valid for 60 seconds), which needs a credential allowed to mint sandbox
access tokens, or a caller-supplied `accessToken` of that kind. Any other
credential (an API key, the token a create returned, a longer-lived token)
makes a browser `attach()` throw `UnsupportedOperationError` instead of going in
the URL. The Python and Go SDKs already sent the header.
