**CLI: `secret set` no longer overwrites a secret created concurrently** —
when the secret does not exist, the create is sent with `If-None-Match: *`,
so a secret another caller created in the meantime is reported (412
`SECRET_ALREADY_EXISTS`, or 409 `CONFLICT` while that create is still in
progress) instead of replaced; run the command again to update it.
