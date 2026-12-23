**Migration tool: Git is started from an installed location** — both
migration tools start Git by its absolute path instead of by the bare name
`git`, which Windows also looks up in the working directory. Git is the first
one found in an absolute `PATH` entry (on Windows `git.com` or `git.exe`, in
`PATHEXT` order); relative entries, the current directory and entries inside
the project or the Git checkout that holds it (such as `node_modules/.bin` or
an activated virtual environment) are skipped, so a program in the project
never runs as Git. When no such entry has Git, the tools proceed with the note
that Git is not installed, as before.
