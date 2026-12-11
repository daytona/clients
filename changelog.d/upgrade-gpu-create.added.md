**Migration tool: `create_gpu` / `createGpu` for 0.x GPU creates** — under
`--suggest-v2`, both tools suggest `create_gpu()` / `createGpu()` for a 0.x
`create()` whose inline resources (`Resources(gpu=..., gpu_type=...)` /
`resources: { gpu, gpuType }`) set a GPU type, or a GPU count other than a
literal zero. A literal zero (`0`, `0.0`, `-0`) asked for no GPUs, so that
create keeps the plain `create()` suggestion. The count becomes `gpu_count` /
`gpuCount`, and 0.x type names become v2's lowercase names (`GpuType.H100`
becomes `"h100"`). Values the tool cannot vouch for (a count or type it cannot
read, a type v2 does not name, a literal v2 refuses) are passed as written
with a note, and a 0.x Dockerfile image adds the build step. Both tools give
the same suggestions for the same 0.x code; the migration guide lists the
details. In a file that uses the SDK, a comparison of an uppercase 0.x GPU type name
such as `"H100"` with a `gpu_type` / `gpuType` field, or a `case` of that name
in a `match` / `switch` on the field, gets a suggestion to compare with the
lowercase name.
