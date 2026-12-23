**Migration tool: Git is started from an installed location** — both
migration tools start Git by its absolute path instead of by the bare name
`git`, which Windows also looks up in the working directory. Git is the first
one found in an absolute `PATH` entry (on Windows `git.com` or `git.exe`, in
`PATHEXT` order). Relative entries, the current directory, entries inside the
project or the Git checkout that holds it, and entries inside a
`node_modules`, `.venv` or `venv` directory of the project, the current
directory or any directory above them are skipped, by their path as written
and with links resolved, so a program in the project never runs as Git. When
no entry has Git, the tools proceed with the note that Git is not installed,
as before; when Git is found only in skipped entries, a writing run is
refused with the new reason `git-in-project` (exit 2) unless `--force` is
passed.
