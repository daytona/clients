**GPU type in the CLI sandbox detail** — `sandbox get` (and `create`, `wait`
and the lifecycle actions when they print the sandbox) shows `gpu_type`, the
GPU type the sandbox was placed on, next to `gpu_count` whenever the API
reports one, and the MCP server's sandbox summaries carry it as `gpu_type`.
Shell completion for `--gpu-type` offers the API contract's GPU types.
