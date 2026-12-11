**macOS outbound proxy removal** — Python and TypeScript report HTTP 409
`MACOS_OUTBOUND_PROXY_REMOVAL_REQUIRES_STOP` as `ConflictError`. In Go, match
`ErrMacosOutboundProxyRemovalRequiresStop` with `errors.Is`. If you receive
this error on a persistent sandbox, stop it, read its policy and ETag, then
retry removal. An ephemeral sandbox cannot stop; create a replacement
without the proxy.
