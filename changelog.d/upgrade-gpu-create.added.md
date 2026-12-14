**Migration tool: `create_gpu` / `createGpu` for 0.x GPU creates** — under
`--suggest-v2`, both tools suggest `create_gpu()` / `createGpu()` for a 0.x
`create()` whose inline resources (`Resources(gpu=..., gpu_type=...)` /
`resources: { gpu, gpuType }`) ask for GPUs: a GPU count other than a literal
zero, or a GPU type with no count. A literal zero count (`0`, `0.0`, `-0`)
asks for no GPUs, so that create keeps the plain `create()` suggestion even
when it also sets a type. The count becomes `gpu_count` /
`gpuCount`, and 0.x type names become v2's lowercase names (`GpuType.H100`
becomes `"h100"`). A 0.x type that v2 does not name (`GpuType.B200`, `"RTX-4090"`) is
also lowercased (`"b200"`, `"rtx-4090"`), with a note that the API may not offer it; a type
name the tool does not know is passed unchanged. Values the tool cannot vouch
for (a count or type it cannot read, a literal v2 refuses) are passed as
written with a note, and a 0.x Dockerfile image adds the build step. In a file that
uses the SDK, a comparison of an uppercase 0.x GPU type name such as `"H100"`
with a `gpu_type` / `gpuType` field, or a `case` of that name in a `match` /
`switch` on the field, gets a suggestion to compare with the lowercase name.
Every other read of a 0.x `GpuType` member (`[GpuType.H100]`,
`GpuType["B200"]`) gets a suggestion naming the lowercase type name v2 takes,
and says when v2 `GpuType` does not name the member. Both tools give the same
suggestions for the same 0.x code; the migration guide lists the details.
