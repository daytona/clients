**`.v0`: empty credential values count as unset** — with the 0.242.0 bundle,
an empty `DAYTONA_API_KEY`, `DAYTONA_JWT_TOKEN` or `DAYTONA_ORGANIZATION_ID`
in the environment, `.env.local` or `.env` is skipped, so an empty line in
`.env.local` no longer hides the value in `.env`.
