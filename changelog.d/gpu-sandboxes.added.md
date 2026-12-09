**GPU sandboxes (Python)** — `create_gpu()` creates a GPU sandbox from a registered
image with `POST /sandboxes/gpu`, taking `gpu_type` and `gpu_count`. `GpuType`
lists the offered types (`GpuType.H100`, and `GpuType.GB10` for a whole NVIDIA DGX Spark) and is open: any
other type name is sent unchanged, so a new type works without an SDK upgrade.
Sandboxes report `gpu_count`, and the sandbox class (and the search filter in
both SDKs and the CLI) gains `"gpu"`. Creating one needs GPU access enabled for
the organization (`FeatureNotEnabledError` otherwise).
