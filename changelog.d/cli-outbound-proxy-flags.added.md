**CLI: `--outbound-proxy` flags** — on Linux sandboxes, `sandbox create` and
`sandbox network-policy set` take `--outbound-proxy URL` and
`--outbound-proxy-credentials-secret NAME`, which send web egress through an
HTTP or HTTPS forward proxy; `network-policy get` shows it. `create-macos` has
no such flag. Because `set` replaces the whole policy, `--outbound-proxy` there
needs `--allow-domain`, `--allow-cidr` or `--block-all` beside it.
