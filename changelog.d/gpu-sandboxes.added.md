**GPU sandboxes** — Python `create_gpu()`, TypeScript `createGpu()` and Go
`CreateGPU` create a GPU sandbox from a registered image with
`POST /sandboxes/gpu`, taking a GPU type (Python `gpu_type`, TypeScript
`gpuType`, Go `GPUType`) and a GPU count (default 1). The type (Python and
TypeScript `GpuType`, Go `GPUType`) lists the offered types (`gb10`, a whole
NVIDIA DGX Spark, and `h100`) and is open: any other type name, or several in
order of preference, is sent unchanged, and the API validates them. Sandboxes
report their GPU count (Python `gpu_count`, TypeScript `gpuCount`, Go
`SandboxInfo.GPUCount`; absent until a read reports it, while `0` is a
reported count), and the handle JSON (`to_json()` / `toJSON()` / `ToJSON()`)
carries it as `gpuCount`. The sandbox class and the search filter gain
`"gpu"` in the three SDKs (Go `SandboxClassGPU`), and the CLI completes
`gpu` for `sandbox search --class`. A GPU create leaves the handle's class
unset until a read reports it, since the class can depend on the GPU type (a
GB10 sandbox is expected to report `linux`).
Creating one needs GPU access enabled for the organization
(`FeatureNotEnabledError`, Go `ErrFeatureNotEnabled`, otherwise).
