**GPU sandboxes (Python)** — `create_gpu()` creates a GPU sandbox from a registered
image with `POST /sandboxes/gpu`, taking `gpu_type` and `gpu_count`. `GpuType`
lists the offered types (`GpuType.H100`, and `GpuType.GB10` for a whole NVIDIA DGX Spark) and is open: any
other type name is sent unchanged, so a new type works without an SDK upgrade.
Sandboxes report their GPU count (Python `gpu_count`, TypeScript `gpuCount`, Go
`SandboxInfo.GpuCount`), and the handle JSON (`to_json()` / `toJSON()` /
`ToJSON()`) carries it as `gpuCount`. The sandbox class gains `"gpu"` in the
Python, TypeScript and Go SDKs (Go `SandboxClassGPU`), as does the search filter
in the three SDKs and the CLI. Creating one needs GPU access enabled for
the organization (`FeatureNotEnabledError` otherwise).
