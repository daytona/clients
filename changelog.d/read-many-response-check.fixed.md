**`read_many` / `readMany` / `ReadMany` return exactly what was asked for** —
the bulk read now checks the response against the requested paths: it returns
one entry per path (in `files` or in `errors`), and a response with a part for
a path that was not requested, a second part for a path, a missing path or data
after its end raises `BadRequestError` (Go `ErrBadRequest`) instead of being
merged into the result. File contents that look like multipart framing can no
longer replace another file's contents, add entries, or drop files without an
error. A path listed twice is requested once, and a file that fails while it is
sent is reported in `errors` only, without its incomplete contents.
