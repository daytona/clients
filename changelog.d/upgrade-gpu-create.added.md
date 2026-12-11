**Migration tool: `create_gpu` / `createGpu` for 0.x GPU creates** — when a
0.x `create()` asks for GPUs (an inline `Resources(gpu=..., gpu_type=...)` /
`resources: { gpu, gpuType }` with a count that is not a numeric literal zero
such as `0`, `0.0` or `-0`, or a type and no count), `--suggest-v2` in both tools suggests `create_gpu()` /
`createGpu()` with `gpu_count` / `gpuCount` and the type converted to v2's
lowercase names (`GpuType.H100` or `GpuType["H100"]` becomes `"h100"`,
whatever `GpuType` the file imports); a type name string neither version
knows is passed as written, with a note. A whole-number literal count is written as
an integer (`1.0` and `1e0` become `1`). A count that is not a numeric literal
is passed as written with a note that a count of 0 keeps `create()`, a 0.x
type that v2 does not name (`GpuType.B200`, ...) is passed as its lowercase
name with a note, and a type it cannot read is passed as written with a note.
A 0.x `Image.from_dockerfile(...)` / `Image.fromDockerfile(...)` image adds
the build step to the GPU form's notes. In a file that uses the SDK (an import, a
TypeScript re-export, or a run-time load: `importlib.import_module` / `__import__`, `require` /
`import()`), a `==` / `!=` (TypeScript also `===` / `!==`) comparison of an
uppercase 0.x GPU type name such as `"H100"` with a `gpu_type` / `gpuType`
field (`getattr(sandbox, "gpu_type")` / `sandbox['gpuType']` too), and a
`case` of that name in a `match` / `switch` on the field, gets a suggestion
to compare with the lowercase name. Both tools give the same
suggestions for the same 0.x code. The migration guide lists the GPU form.
