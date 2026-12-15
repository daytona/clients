**GiB memory and disk fields** — the GiB fields `memory`, `memory_max`, `disk`
and `disk_max` of Linux/GPU `Resources` (TypeScript `memory`, `memoryMax`,
`disk`, `diskMax`; Go `MemoryGiB`, `MemoryMaxGiB`, `DiskGiB`, `DiskMaxGiB`),
the `memory` and `disk` fields of macOS `MacosResources` (Go
`MacOSResources.MemoryGiB` and `DiskGiB`), and the corresponding sandbox reads
are deprecated in favour of the MiB fields, and are removed in 3.0. They keep
working through 2.x. Python raises a `DeprecationWarning` each time a
`Resources` or `MacosResources` is built with one; TypeScript in Node.js emits
one `DeprecationWarning` process warning per process when a create uses one
(runtimes without `process.emitWarning`, such as browsers, emit none); Go
marks them `// Deprecated:`. Multiply a GiB value by 1024 to get the MiB value
(`memory=4` becomes `memory_mib=4096`). A create that sizes memory or disk in
GiB without the MiB field sends an `X-Daytona-Deprecated: resources-gib`
header, so Daytona can tell who to notify before the GiB fields are removed.
