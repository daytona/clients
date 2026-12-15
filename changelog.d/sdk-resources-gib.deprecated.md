**GiB memory and disk fields** — the GiB fields `memory`, `memory_max`,
`disk` and `disk_max` of `Resources` and `MacosResources` (TypeScript
`memory`, `memoryMax`, `disk`, `diskMax`; Go `MemoryGiB`, `MemoryMaxGiB`,
`DiskGiB`, `DiskMaxGiB`) and of sandbox reads are deprecated in favour of the
MiB fields, and are removed in 3.0. They keep working through 2.x. Setting
one on a create warns once (Python `DeprecationWarning`, TypeScript a
`DeprecationWarning` process warning). Multiply a GiB value by 1024 to get
the MiB value (`memory=4` becomes `memory_mib=4096`).
A create that sizes memory or disk in GiB without the MiB field sends an
`X-Daytona-Deprecated: resources-gib` header, so Daytona can tell who to
notify before the GiB fields are removed.
