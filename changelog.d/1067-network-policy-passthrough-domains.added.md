**TLS passthrough domains in network policies** — a network policy can name
allowed domains whose HTTPS connections on TCP port 443 are relayed by SNI
without TLS termination (Python `passthrough_domains`, TypeScript `passthroughDomains`, Go
`NetworkPolicySpec.PassthroughDomains`), on create and on a network policy
update, and the policy reads them back (`NetworkPolicy.passthrough_domains` /
`passthroughDomains` / `PassthroughDomains`). HTTP on those connections is not
inspected, so a destination that shares a TLS endpoint with other hosts can be
used for domain fronting, and secrets are never substituted on them. An update
replaces the whole policy and applies asynchronously: send the passthrough
domains together with the allow lists to keep, from the policy and ETag just
read. The CLI adds `--passthrough-domain` to `sandbox create`, `create-macos`,
`create-gpu` and `sandbox network-policy set`.
