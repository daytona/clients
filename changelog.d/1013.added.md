**CLI release provenance** — every CLI release asset (the six binaries,
`install.sh`, `install.ps1` and `SHA256SUMS`) carries a build-provenance
attestation from the publish workflow, so
`gh attestation verify <file> --repo daytona/clients --signer-workflow daytona/clients/.github/workflows/sdk_publish.yaml`
confirms that a downloaded file is the one the release workflow built and
published.
