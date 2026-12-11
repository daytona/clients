**CLI GPU sandboxes** — `daytona sandbox create-gpu <image>` creates a GPU
sandbox (`POST /sandboxes/gpu`), as `create_gpu()` / `createGpu()` /
`CreateGPU` do in the SDKs. `--gpu-type` takes one type or several in order
of preference (repeatable or comma-separated; shell completion offers `gb10`
and `h100`, and any other name is sent as given), and `--gpu-count` the
number of GPUs (default 1). It takes the Linux create's flags except
`--persistent`, `--spot`, `--cpu-arch`, `--cpu-type` and `--wake-on-request`,
and its lifecycle actions are `delete` only. A `--file` body's `gpu_type` must
be a type name or an array of names, none blank, and its `gpu` must not be
`null` (exit 2). GPU sandboxes must be enabled
for the organization; otherwise the API answers 403 `FEATURE_NOT_ENABLED`
(exit 4). The detail view of one
sandbox (`sandbox get`, and `create`, `wait` and the lifecycle actions when
they print the sandbox) and the MCP server's sandbox summaries show
`gpu_count` whenever the API reports it, and `sandbox fork` refuses a
sandbox of class `gpu` with an error that says a GPU sandbox cannot be forked
(exit 6), not the generic unknown-class one.
