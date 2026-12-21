**Mac reservation dry-run total** — `daytona reservation create --dry-run` now
shows the balance the purchase needs, in its text and in the JSON
`total_cents`. With `--count` above 1, it could show up to a cent too much per
Mac, because it rounded up each Mac's price before adding them.
