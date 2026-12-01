**`find_by_name()` / `findByName()` / `FindByName` retry a transiently failed
page** — each page read now gets the same bounded retry as `iter()` /
`ListAll` (a dropped connection, HTTP 429 other than `LIMIT_EXCEEDED`, 502,
503 or 504, at most three reads of a page); before, one such failure ended the
lookup.
