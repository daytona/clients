**`sandbox ssh` input validation** — `ssh` is started only when the gateway
host is an IP address or a plain DNS name: ASCII letters, digits and dots, plus
hyphens inside a label (none at a label's start or end), with no trailing dot,
port, user, path or other punctuation, labels of 1 to 63 bytes, at most 253
bytes in all, and a last label that is not a number. The sandbox id and the
access token must hold only letters, digits, `.`, `_` and `-`. The gateway's
known-hosts file is keyed by the exact host written to the SSH configuration.
`sandbox ssh` no longer reads the sandbox's toolbox proxy URL, which it never
contacts.
