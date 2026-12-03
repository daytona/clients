**Text reads of invalid UTF-8 raise `BadRequestError`** — `read_text()` /
`readText()` on content that is not valid UTF-8 now raise `BadRequestError`
(400, `BAD_REQUEST`, source `SDK`) naming the path and pointing to
`read_bytes()` / `readBytes()`, with the decoder's error as the cause
(Python `UnicodeDecodeError` as `__cause__`, TypeScript `TypeError` as
`cause`), instead of raising that decoder error itself. Code that caught `TypeError`
in TypeScript catches `BadRequestError` instead. In Python, 2.7.0 raised a
plain `BadRequestError`; later releases raise its subclass `TextDecodeError`,
which is also a `UnicodeDecodeError`, so `except UnicodeDecodeError` (or
`ValueError` / `UnicodeError`) catches it again. Why: the raw
decoder error named neither the file nor the way to read it, and the three
SDKs disagreed; Go's `ReadText` already returned `ErrBadRequest`, and its
message now names the path too. Only the failure changes: valid text reads
as before.
