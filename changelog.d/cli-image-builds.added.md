**CLI `image builds`** — `daytona image builds <id-or-name>` lists an image's
builds, newest first (status, failure cause, start time, duration, builder size,
region, whether it is billable and its charge status, error), with `--limit`, `--cursor`, `--all` and
`-o json`; `daytona image get` shows the newest build as `last_build`.
