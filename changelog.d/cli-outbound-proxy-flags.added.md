**CLI: `--outbound-proxy` flags** — `sandbox create`, `sandbox create-macos`, and
`sandbox network-policy set` take `--outbound-proxy URL` and
`--outbound-proxy-credentials-secret NAME`, which send web egress through an
HTTP or HTTPS forward proxy where support is enabled. `network-policy get`
shows it. Because `set` replaces the whole policy, `--outbound-proxy` there
needs `--allow-domain`, `--allow-cidr` or `--block-all` beside it.
