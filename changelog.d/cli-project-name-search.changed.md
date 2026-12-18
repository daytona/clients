**CLI: project names are looked up through search** — with a `daytona login`
session (or a login token passed with `--api-key`), a project name given to
`project use`, `get`, `update`, `delete`, the budget and lifecycle commands or
`--project` / `DAYTONA_PROJECT` is looked up with one exact-name search and
confirmed with a read of that project, instead of reading every page of the
organization's project list. The rules are unchanged: a name that search does not
match exactly (a project created a moment ago, a different case, a deployment
without project search) is resolved over the full list as before, with the same
ambiguity and not-found errors, ids are used as given, and API keys keep using
the list.
