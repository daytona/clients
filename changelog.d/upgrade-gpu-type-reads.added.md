**Migration tool: 0.x `GpuType` values** — under `--suggest-v2`, both tools
mark every read of a 0.x `GpuType` member outside a create they convert
(`[GpuType.H100]`, `sandbox.gpu_type == GpuType.H100`, `GpuType["H100"]`): its value is the
uppercase 0.x name, so the suggestion names the lowercase type name v2 takes
(`"h100"`), and says when v2 `GpuType` does not name the member
(`GpuType.B200` becomes `"b200"`, which `create_gpu()` / `createGpu()` sends
unchanged). In TypeScript, v2 `GpuType` is a type with no runtime value.
