**Migration tool: `create_gpu` / `createGpu` for 0.x GPU creates** — when a
0.x `create()` provably asks for GPUs (an inline `Resources(gpu=...,
gpu_type=...)` / `resources: { gpu, gpuType }` with a count other than 0, or a
type and no count), `--suggest-v2` in both tools suggests `create_gpu()` /
`createGpu()` with `gpu_count` / `gpuCount` and the type converted to v2's lowercase names
(`GpuType.H100` becomes `"h100"`, whatever `GpuType` the file imports);
a 0.x type that v2 does not name (`GpuType.B200`, ...) is passed as its
lowercase name with a note, and a type it cannot read is passed as written
with a note. A `==` / `!=` (TypeScript also `===` / `!==`) comparison of an
uppercase 0.x GPU type name such as `"H100"` with an expression that names a
GPU gets a suggestion to compare with the lowercase name. The migration guide
lists the GPU form.
