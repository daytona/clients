**API endpoint from a dotenv file (TypeScript)** — `daytona.v2` now throws
`BadRequestError` before any request when `DAYTONA_V2_API_URL` is set to a
non-default endpoint and a dotenv file that Node or Bun may have loaded from the
working directory (`.env`, `.env.local`, `.env.<mode>` and their `.local`
variants, a `--env-file` path or `DOTENV_CONFIG_PATH`) also sets it; `daytona.v0`
does the same for `DAYTONA_V0_API_URL`. Bun loads those files on its own, as
`node --env-file` and `node -r dotenv/config` do, so the endpoint could come from
whatever directory the program runs in. Set the variable in the environment of
the process instead. The 0.x SDK already refused this case for its own endpoint
variables.
