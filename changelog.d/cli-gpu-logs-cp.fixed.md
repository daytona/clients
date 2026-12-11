**CLI logs and file copies on GPU sandboxes** — `daytona sandbox logs` and
`daytona sandbox cp` refused a sandbox of class `gpu` as an unsupported
class; they now read its logs and copy its files as on a Linux sandbox.
