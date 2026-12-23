**NVIDIA RTX PRO 6000 GPU type** — The SDKs and the CLI name the GPU type
`rtx-pro-6000` (NVIDIA RTX PRO 6000) beside `gb10` and `h100`: Python
`GpuType.RTX_PRO_6000`, TypeScript `GpuType` `'rtx-pro-6000'`, Go
`GPUTypeRTXPro6000`, and `daytona sandbox create-gpu --gpu-type` completion.
The GPU type stays open, so earlier releases already send and report the name
as a plain string. The migration tool now passes a 0.x
`GpuType.RTX_PRO_6000` (or `"RTX-PRO-6000"`) to `create_gpu` / `createGpu` as
`"rtx-pro-6000"` without the note for a type v2 does not name.
