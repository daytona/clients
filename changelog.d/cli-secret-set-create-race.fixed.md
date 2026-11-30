**CLI: `secret set` no longer overwrites a secret created concurrently** —
when the secret does not exist, the create is sent with `If-None-Match: *`,
so a secret another caller created in the meantime is reported (412
`SECRET_ALREADY_EXISTS`) instead of replaced.
