**CLI toolbox requests use sandbox access tokens** — `daytona sandbox exec`,
`sandbox process`, `sandbox port list`, `sandbox docker status` and the toolbox
requests of `sandbox cp` (its remote path check and `-r` copies) no longer send
your API credential (a login's credentials or a static key) to the sandbox's
toolbox. Before its first toolbox request, each command mints a sandbox access
token for that sandbox with the API credential, valid for five minutes, with no
preview ports and only the operations it needs, and mints a new one before it
expires when it keeps sending requests. A `sandbox cp` that only moves one file
over a pre-signed URL mints none. When the API refuses the mint, the command
fails with that error instead of falling back to the API credential, as
`sandbox ssh` already does.
