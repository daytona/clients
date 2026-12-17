**Toolbox and build-context part URLs require HTTPS** — the Python,
TypeScript and Go SDKs use a toolbox URL returned by the API, and the
pre-signed file and MCP URLs built on it, only over `https`, and send a
build-context archive part only to an `https` part URL. Plain `http` is
accepted for `localhost`, `127.0.0.1` and `[::1]`, and for any host when the
client's own API URL uses `http`. The URL is checked exactly as returned, so
one with surrounding spaces, a control character or no host is refused as
well. A refused URL is `BadRequestError` (Go `ErrBadRequest`) before a request
is sent to it; the error names neither the URL nor a credential. A toolbox URL
passed by the caller (`toolbox_url` / `toolboxUrl` / `ToolboxURL`) is used as
given.
