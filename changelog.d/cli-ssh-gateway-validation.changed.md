**`sandbox ssh` input validation** — `ssh` is started only when the gateway
host is an IP address or a plain DNS name (no trailing dot, port, user, path,
leading `=` or `-`, or punctuation, and a last label that is not a number),
and when the sandbox id and the access token hold only letters, digits, `.`,
`_` and `-`. The gateway's known-hosts file is keyed by the exact host written
to the SSH configuration.
