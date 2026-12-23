**Migration tool: Git is started from an installed location** — both
migration tools start Git by its absolute path, found in the absolute `PATH`
entries (on Windows `git.com` or `git.exe`, in `PATHEXT` order) that name
neither the project nor the current directory, instead of by the bare name
`git`, which Windows also looks up in the working directory. A program named
`git` in the project or the current directory never runs. When no such entry
has Git, the tools proceed with the note that Git is not installed, as
before.
