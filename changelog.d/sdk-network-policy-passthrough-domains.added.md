**TLS passthrough domains in the network policy** — the Python, TypeScript,
and Go SDKs send `passthrough_domains` (Python) / `passthroughDomains`
(TypeScript) / `NetworkPolicySpec.PassthroughDomains` (Go) in the network
policy of a create and of `update_network_policy` / `updateNetworkPolicy` /
`UpdateNetworkPolicy`. Each entry must also be in the domain allow list; TCP
443 connections to a listed domain are forwarded without TLS termination, so
the client sees the upstream's own certificate (for certificate pinning, mTLS
and HTTP/2), and secrets are never substituted on them. The policy reads the
list back as `passthrough_domains` (`None` when empty) / `passthroughDomains`
(absent) / `PassthroughDomains` (nil). A policy without the field sends the
same request as before.
