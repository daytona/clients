**Outbound proxy in the network policy** — on Linux sandboxes, the Python,
TypeScript and Go SDKs send web egress through an HTTP or HTTPS forward proxy:
`outbound_proxy={"url": ..., "credentials_secret": ...}` (Python) /
`outboundProxy: { url, credentialsSecret }` (TypeScript) /
`NetworkPolicySpec.OutboundProxy` (Go) in the network policy of a create and of
`update_network_policy` / `updateNetworkPolicy` / `UpdateNetworkPolicy` (macOS
sandboxes refuse it on both). The policy reads it back as `outbound_proxy`
(`None` when egress is not proxied) / `outboundProxy` (`undefined`) /
`OutboundProxy` (nil). A credentials secret needs an `https` proxy URL, checked
before sending, and an empty one means no credentials in all three SDKs. A
create without the option sends the same request as before; an update
replaces the whole policy, so one without `outbound_proxy` removes an existing
proxy.
