**Outbound proxy in the network policy** — on Linux and macOS sandboxes
where support is enabled, the Python, TypeScript, and Go SDKs send web
egress through an HTTP or HTTPS forward proxy:
`outbound_proxy={"url": ..., "credentials_secret": ...}` (Python) /
`outboundProxy: { url, credentialsSecret }` (TypeScript) /
`NetworkPolicySpec.OutboundProxy` (Go) in the network policy of a create and of
`update_network_policy` / `updateNetworkPolicy` / `UpdateNetworkPolicy`.
The policy reads it back as `outbound_proxy` (`None` when egress is not
proxied) / `outboundProxy` (`undefined`) / `OutboundProxy` (nil).
A credentials secret needs an `https` proxy URL. The SDKs check the URL
before sending, and an empty secret name means no credentials.
A create without the option sends the same request as before. An update
replaces the whole policy, so one without `outbound_proxy` requests removal of
an existing proxy.
