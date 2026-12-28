**Route macOS TCP connections through an outbound proxy** — on a supported
reserved Mac without volumes, set `outbound_proxy.transparent_tcp` (Python),
`outboundProxy.transparentTcp` (TypeScript) or `OutboundProxySpec.TransparentTCP`
(Go) on create or when replacing the network policy. The CLI adds
`--outbound-proxy-transparent-tcp` to `sandbox create-macos` and
`sandbox network-policy set`. The proxy handles SSH and database connections
as well as web traffic. Other traffic, including UDP, is blocked. Turning
this on closes open connections. To turn it off without allowing direct
connections, keep `block_all` set to `true` in the replacement policy.
