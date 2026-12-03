**CLI `sandbox exec --shell` and `--login`** — `daytona sandbox exec <id>
--shell -- …` runs the words after `--` as one shell command line in the
sandbox's shell (`bash`, else `sh`), joined with single spaces exactly as
`sandbox session run` joins them, so pipes, redirects, globs and variables
work; `--login` (only with `--shell`) runs it in a login shell. Without
`--shell`, `exec` still runs the program directly with no shell and sends the
same request as before.
