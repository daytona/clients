**CLI: outbound proxy in `sandbox create --file`** — the `--file` body of
`sandbox create` and `sandbox create-macos` accepts
`network_policy.outbound_proxy` (`url`, optional `credentials_secret`), which
sends the sandbox's web egress through an HTTP or HTTPS forward proxy; it was
refused as an unknown field before.
