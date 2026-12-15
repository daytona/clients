**GPU type on sandbox reads** — Sandboxes report the GPU type they were
placed on (Python `gpu_type`, TypeScript `gpuType`, Go `SandboxInfo.GPUType`),
such as `h100`, or `gb10` for a DGX Spark; with a GPU type preference list it
is the type the sandbox got. It is read from `get()`, `refresh_data()` /
`refreshData()` / `Refresh`, and list and search items, and the handle JSON
(`to_json()` / `toJSON()` / `ToJSON()`) carries it as `gpuType`. It is open: a
type this SDK release does not list is kept as reported (Python a plain
string, equal to the matching `GpuType` member; TypeScript a `GpuType` or any
other string; Go any `GPUType` value). It is absent until a read reports it,
for a sandbox without GPUs, and while a GPU sandbox is not yet placed on a
machine. The offered types (`GpuType`, Go `GPUType` constants) now follow the
API contract's list.
