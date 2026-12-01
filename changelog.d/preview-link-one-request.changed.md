**`preview_link()` / `previewLink()` / `PreviewLink` make one request fewer** —
for a private port of a handle that mints its own tokens, the port-scoped
token is now minted first and returned with the endpoint's URL, so the
preview-url route, whose token was discarded, is no longer called. A failed
mint, or a handle that cannot mint, still uses the preview-url route's token.
Python, TypeScript and Go.
