**CLI `secret set` updates in place** — on an existing secret, `daytona secret
set` now sends one partial update (`PATCH`) with the value and only the
metadata options given, instead of reading the secret and replacing it whole.
Concurrent updates no longer overwrite each other's metadata with what an
earlier read saw, and the command no longer needs read access to secrets. An
existing secret with no allowed domains, whose value reaches no host, gets a
warning on stderr (also with `--quiet`). A secret that does not exist yet is
still created conditionally: if another caller creates it first, the command
fails with 412 `SECRET_ALREADY_EXISTS` (or 409 `CONFLICT` while that create
is in progress); run it again to update it.
