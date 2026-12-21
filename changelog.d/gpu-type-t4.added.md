**NVIDIA T4 GPU type** — The SDKs and the CLI name the GPU type `t4`
(NVIDIA T4) beside `gb10` and `h100`: Python `GpuType.T4`, TypeScript
`GpuType` `'t4'`, Go `GPUTypeT4`, and `daytona sandbox create-gpu --gpu-type`
completion. The GPU type stays open, so earlier releases already send and
report the name as a plain string. The migration tool now passes a 0.x
`"T4"` type name to `create_gpu` / `createGpu` as `"t4"` without the note for
a type v2 does not name.
