**CLI: `--yes` help names the commands that need it** — the `--yes` flag,
`config set` and the `DAYTONA_YES` documentation now list the commands that
ask for confirmation (every `delete`, `remove`, `revoke` and `leave` command,
Mac reservation purchases, `reservation renew`, `reservation update
--auto-renew=true`, `billing plan set` and `billing automatic-top-up set`)
instead of all "destructive and billable actions", and say that `--dry-run`
previews and every other command, including creates that buy no Mac
reservation and the other billing writes, never ask.
