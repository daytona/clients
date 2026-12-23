**TLS passthrough domains in network policies** — a network policy can name
allowed domains whose HTTPS connections are relayed without TLS termination
(Python `passthrough_domains`, TypeScript `passthroughDomains`, Go
`NetworkPolicySpec.PassthroughDomains`), on create and on a network policy
update, and the policy reads them back (`NetworkPolicy.passthrough_domains` /
`passthroughDomains` / `PassthroughDomains`). HTTP on those connections is not
inspected, and secrets are never substituted on them. The CLI adds
`--passthrough-domain` to `sandbox create`, `create-macos`, `create-gpu` and
`sandbox network-policy set`.
