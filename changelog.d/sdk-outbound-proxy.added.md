**Outbound proxy in the network policy** — the Python, TypeScript and Go SDKs
send a sandbox's web egress through an HTTP or HTTPS forward proxy:
`outbound_proxy={"url": ..., "credentials_secret": ...}` (Python) /
`outboundProxy: { url, credentialsSecret }` (TypeScript) /
`NetworkPolicySpec.OutboundProxy` (Go) in the network policy of a Linux create
and of `update_network_policy` / `updateNetworkPolicy` / `UpdateNetworkPolicy`.
The policy reads it back as `outbound_proxy` / `outboundProxy` /
`OutboundProxy` (absent when egress is not proxied). A credentials secret needs
an `https` proxy URL, checked before sending, and an empty one means no
credentials in all three SDKs; requests without the option are unchanged.
