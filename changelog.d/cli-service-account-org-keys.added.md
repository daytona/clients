**CLI: organization API keys owned by a service account** — `daytona org-key
mint` takes `--service-account`, `--assignable-project-permissions` (the most
the key may grant to the project API keys it creates, checked against the
project permission catalog) and `--expires-at` (the same setting as
`--expires`); `daytona org-key revoke --revoke-minted-keys` also revokes every
active project API key the key created; the new `daytona org-key get` shows
the owning service account, the assignable permissions and the number of
active project API keys the key created, and `org-key list` adds those
columns when at least one listed key reports them.
