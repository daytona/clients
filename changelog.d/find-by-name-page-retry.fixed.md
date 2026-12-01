**`find_by_name()` / `findByName()` retry a transiently failed page** — each
page read now gets the same bounded retry as `iter()` (a dropped connection,
HTTP 429 other than `LIMIT_EXCEEDED`, 502, 503 or 504), as Go's `FindByName`
already did.
