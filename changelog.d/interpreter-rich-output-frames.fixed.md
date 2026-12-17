**Large interpreter outputs are no longer lost** — `run_code()` /
`runCode()` / `RunCode` and `interpreter.run()` return a rich output (a plot,
an HTML table, a large `execute_result`) or an error that the sandbox splits
across several log frames, which is anything over 64 KiB, as one entry of
`results` (or as `error`) instead of dropping it with no sign. In Go,
`OnOutput` receives such an output once, when its last frame arrives. An
output whose log was cut short (a run that timed out before its whole log was
read, or a log the sandbox no longer holds from the start) is still left out,
as is a rich payload that is not an output object, but each is now reported: a
`RuntimeWarning` in Python, a process warning with code
`DAYTONA_INTERPRETER_OUTPUT_DROPPED` in TypeScript (in runtimes that have
`process.emitWarning`), and a warning through the client's logger in Go. When
the sandbox no longer holds the start of the log, the outputs after the lost
part are kept.
