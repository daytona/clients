**API-supplied URLs with a backslash are refused** — a toolbox or
build-context part URL returned by the API that contains a backslash is now
refused by the Python, TypeScript and Go SDKs, as one with a control character
already is: URL parsers disagree on the host of such a URL. The Python SDK
also requires the host httpx sends the request to to be the host it checked.
A refused URL is `BadRequestError` (Go `ErrBadRequest`) before a request is
sent to it.
