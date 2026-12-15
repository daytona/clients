**Spot GPU sandboxes** — Python `create_gpu(spot=True)`, TypeScript
`createGpu(image, { spot: true })`, Go `CreateGPUOptions.Spot` and the CLI's
`daytona sandbox create-gpu --spot` create a GPU sandbox on discounted
interruptible capacity. A spot GPU sandbox is deleted without notice when an
on-demand GPU sandbox needs its GPUs; its `spot_evicted_at` (Python
`spot_evicted_at`, TypeScript `spotEvictedAt`, Go `SandboxInfo.SpotEvictedAt`)
then records when. Spot is not available with GPU type `gb10`. The SDKs send
`spot` only when it is true, so a GPU create without it stays on-demand. A spot
create never waits for GPU capacity: when no GPU machine in the region can
take it now, the API answers 503 `SERVICE_UNAVAILABLE`. The CLI's `--file`
body for `sandbox create-gpu` accepts `spot`, and the Daytona MCP's API index
lists it on the `create_gpu_sandbox` operation.
