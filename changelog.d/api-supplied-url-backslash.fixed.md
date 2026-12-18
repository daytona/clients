**API-supplied URLs with a backslash are refused** — the Python, TypeScript
and Go SDKs refuse a toolbox or build-context part URL returned by the API
that contains a backslash, as they already refuse one with a control
character. For a plain `http` loopback URL, the Python SDK also checks the
host it connects to. A refused URL is `BadRequestError` (Go `ErrBadRequest`)
before a request is sent to it.
