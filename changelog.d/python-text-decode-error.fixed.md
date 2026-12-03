**Python: `read_text()` on invalid UTF-8 is still a `UnicodeDecodeError`** —
the error `read_text()` raises for content that is not valid UTF-8 is now
`TextDecodeError`, a `BadRequestError` (400, `BAD_REQUEST`, source `SDK`,
same message naming the path) that is also a `UnicodeDecodeError`, so
`except UnicodeDecodeError`, `except UnicodeError` and `except ValueError`
catch it again, as they did before text reads raised `BadRequestError`. It
carries the decoder's `encoding`, `object`, `start`, `end` and `reason`, keeps
the decoder's error as `__cause__`, and survives `pickle` and `copy` with
those fields and that cause. `except BadRequestError` keeps working, and
`str()` is unchanged. TypeScript is unchanged: its decoder threw a plain
`TypeError`, which an SDK error class cannot also be, and which carried no
decoder fields. Go's `ReadText` already returned `ErrBadRequest`.
