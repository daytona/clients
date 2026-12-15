**Memory and disk in MiB** — sandbox sizes now use MiB, the unit the API and
CLI use. `Resources` takes `memory_mib`, `memory_max_mib`, `disk_mib` and
`disk_max_mib` (TypeScript `memoryMib`, `memoryMaxMib`, `diskMib`,
`diskMaxMib`; Go `MemoryMiB`, `MemoryMaxMiB`, `DiskMiB`, `DiskMaxMiB`), and
`MacosResources` takes `memory_mib` and `disk_mib` (TypeScript `memoryMib`,
`diskMib`; Go `MacOSResources.MemoryMiB`, `DiskMiB`), as whole numbers of MiB.
Sandbox reads and `to_json()` / `toJSON()` / Go `ToJSON()` carry the same values in MiB next
to the GiB ones. Setting a GiB field and its MiB field to different sizes
raises `BadRequestError` (Go `ErrBadRequest`) before any request.
