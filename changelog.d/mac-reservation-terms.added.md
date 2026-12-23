**Mac reservation terms** — a Mac reservation can be bought as one term
instead of periods: `term_days` / `termDays` / `TermDays` on
`reservations.create()` and `create_bulk()` / `createBulk()` / `CreateBulk`
takes 1 (24 hours) or 30 (30 days), and automatic renewal then adds one term
of the same length. Reservations report the term they were bought with
(`term_days` / `termDays` / `TermDays`, unset for one bought with periods), and
the Mac catalog's prices list each term on sale (`MacPrice.term_prices` /
`termPrices` / `TermPrices`, of the new `MacTermPrice`). In the CLI,
`reservation create --term-days` buys a term (also with `--count` and
`--dry-run`), `reservation get` shows `term_days`, and
`mac-model list --region` adds a `PRICE_PER_TERM` column.
