**CA certificate fingerprints on macOS sandboxes** — sandbox reads report
the SHA-256 fingerprints of a macOS sandbox's CA certificates (Python
`sandbox.ca_certificate_fingerprints`, TypeScript
`sandbox.caCertificateFingerprints`, Go `SandboxInfo.CACertificateFingerprints`),
in request order; empty when it has none. A batched wait read, which does not
carry them, keeps the handle's.
