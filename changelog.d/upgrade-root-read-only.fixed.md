**Migration tool: files outside the selected root stay read-only** — the
migration tool leaves files outside the selected root unchanged, including
files named by `COMPOSE_FILE`, Compose `include` and symlinks: they are read
only to check deployment settings, and their content is never printed by
`--print` / `--dry` or copied into the project. A symlink inside the root is
left as a symlink, and an absolute `COMPOSE_FILE` entry naming a Python file
or `pyproject.toml` outside the root no longer stops the run with an error.
