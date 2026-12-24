**GiB size warning is shown by default (Python)** — building `Resources` or
`MacosResources` with a GiB field (`memory`, `memory_max`, `disk`,
`disk_max`) now raises a `FutureWarning` instead of a `DeprecationWarning`.
Python hides `DeprecationWarning` unless it comes from `__main__`, so the
warning was rarely seen; `FutureWarning` is shown by default. Code that
filters the warning by category should filter `FutureWarning`. Use the MiB
fields (`memory_mib`, `memory_max_mib`, `disk_mib`, `disk_max_mib`) to
silence it.
