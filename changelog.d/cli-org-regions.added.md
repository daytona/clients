**CLI organization regions** — `org region` manages the regions an
organization runs on its own infrastructure: `list`, `get`, `create`,
`update`, `delete` and `installation`, registration tokens
(`registration-token list/create/delete`), proxy tokens
(`proxy-token list/create/rotate/delete`) and the enrolled runners
(`runner list/get/delete/cordon/uncordon`). A token's secret is printed once,
by the command that creates it. A `proxy-token rotate` with no or a zero
`--overlap` (the default is `0s`) ends the old token at once and asks first; off a
terminal pass `--yes` or set `DAYTONA_YES=1`. The
commands take a login session or an organization API key.
