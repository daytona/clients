**`ImageBuilder` pip packages are always requirements** — `pip_install()` /
`pipInstall()` / `PipInstall()` (Python, TypeScript and Go) now render
`RUN python -m pip install -- <packages>`: the `--` ends pip's option list, so
a package name beginning with `-` (`--index-url=…`, `-e .`) is parsed as a
requirement, as the 0.x Python and TypeScript builders do since 0.232.0, and
no longer as a pip option. Shell quoting did not prevent this. Pip options go in a
`run_commands()` / `runCommands()` / `RunCommands()` line, as before. The
rendered line is the same in the three SDKs.
