**Search iterator for sandboxes** — `search_iter(...)` (Python) and
`searchIter(options)` (TypeScript) walk every page of a sandbox search, taking
the same filters as `search()` (`limit` is the page size). Like `iter()`, a
page read that fails transiently is tried again, and the error that ends the
walk carries `page_cursor` / `pageCursor` to resume from. Go already had
`SearchAll`.
