**CLI toolbox requests use sandbox access tokens** — `daytona sandbox exec`,
`sandbox process`, `sandbox port list`, `sandbox docker status` and the toolbox
requests of `sandbox cp` no longer send your API credential (a login's
credentials or a static key) to the sandbox's toolbox. Each command mints a
sandbox access token for that sandbox with the API credential, valid for five
minutes, with no preview ports and only the operations it needs, and mints a
new one before it expires when the command runs longer. When the API refuses
the mint, the command fails with that error instead of falling back to the API
credential, as `sandbox ssh` already does.
