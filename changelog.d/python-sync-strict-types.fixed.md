**Python sync types under strict mypy** — results of the synchronous client
(`sandbox.process.run()`, `sandbox.exec()`, `sandbox.fs.list()`, …) are typed
under `mypy --strict` instead of reading as `Any`, so a misspelled attribute
such as `result.exit_codee` is reported. The synchronous modules now import
every type their annotations name from the module that defines it; importing
`daytona` loads the same modules as before.
