**CLI: `project search`** — `daytona project search [query]` searches the
projects you can reach in the selected organization: free text over the name
(a word, a phrase prefix or any part of it, case-insensitive), `--name`,
`--name-prefix` (case-sensitive), `--id` (at most 50 distinct ids, checked
before the request), creation and update time bounds,
`--sort name|created_at|updated_at` and `--order`, with `--limit`, `--cursor`
and `--all`. It prints the match count, and `-o json` returns `items`,
`next_cursor`, `total` and `total_relation`. Search is eventually consistent
and needs a `daytona login` session.
