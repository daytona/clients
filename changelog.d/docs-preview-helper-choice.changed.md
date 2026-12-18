**Choosing a preview helper** — the Python and TypeScript docstrings and
READMEs for `sandbox.ports` now say at the point of choice which call gives a
URL that opens without any credential (`expose(port, public=True)` /
`expose(port, { public: true })`), which gives a private URL plus a token sent
in the `X-Daytona-Preview-Token` header (`preview_link` / `previewLink`), and
which gives a private, time-limited URL that carries a token
(`signed_preview_link` / `signedPreviewLink`), with an example of each. The Go
SDK's `Ports` docs say the same.
