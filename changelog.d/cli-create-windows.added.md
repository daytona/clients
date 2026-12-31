**CLI Windows sandboxes** — `daytona sandbox create-windows --image IMAGE`
creates a Windows sandbox (`POST /sandboxes/windows`), as `create_windows()` /
`createWindows()` / `CreateWindows` do in the SDKs. It takes the
`sandbox create` flags except `--volume`, `--user`, `--kvm`, `--cpu-arch`,
`--cpu-type`, `--wake-on-request`, `--passthrough-domain` and the
`--outbound-proxy` flags. `sandbox logs` and `sandbox fork` accept a
Windows sandbox (`sandbox cp` does not yet), and a Windows fork always
copies memory; completion offers `windows` for
`sandbox search --class`. The MCP server's
`daytona_api_write` tool can create one too (`create_windows_sandbox`), and
`--file` accepts `identity`. Windows sandboxes must be enabled for the
organization; otherwise the API answers 403 `FEATURE_NOT_ENABLED` (exit 4).
