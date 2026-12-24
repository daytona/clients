**CA certificates for macOS sandboxes** — `create_macos()` / `createMacos()`
take `ca_certificates` / `caCertificates` (Go `CreateMacOSOptions.CACertificates`):
up to 4 PEM-encoded CA certificates. Processes the sandbox's daemon starts
trust them through the CA bundle environment variables (`SSL_CERT_FILE`,
`REQUESTS_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS` and others), and so does the
platform's egress proxy for the sandbox's upstream connections; apps that use
the macOS system trust store do not. The CLI adds
`sandbox create-macos --ca-certificate FILE`.
