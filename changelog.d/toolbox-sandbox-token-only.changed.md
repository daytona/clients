**Toolbox requests use the sandbox token only** — in the Python, TypeScript
and Go SDKs, a sandbox handle's toolbox calls are sent the sandbox access
token alone. When the handle holds no still-valid token and minting one fails
(any status, 404, 405 and 501 included), the call raises the mint's error
instead of sending the API key or project token; the next call mints again.
A toolbox 401 whose re-mint fails raises that 401 (a mint answered 403 raises
the 403). Ports-scoped preview links still fall back to the route-returned
preview token.
