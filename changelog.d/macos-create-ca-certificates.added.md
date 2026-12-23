**CA certificates for macOS sandboxes** — `create_macos()` / `createMacos()`
take `ca_certificates` / `caCertificates` (Go `CreateMacOSOptions.CACertificates`):
up to 4 PEM-encoded CA certificates that the sandbox's processes and the
platform's egress proxy trust for TLS. The CLI adds
`sandbox create-macos --ca-certificate FILE`.
