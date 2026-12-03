**Python computer-use return annotations** — `computer_use.start()` /
`stop()`, `screen.screenshot()`, `mouse.scroll()`, `display.info()` /
`windows()`, `a11y.tree()` / `find()`, `recording.list()` and
`service.logs()` / `errors()` / `restart()` are annotated with the
`…Response` names `daytona.v2` exports, as in TypeScript, instead of class
names it does not export (`ComputerUseScreenshot`,
`ComputerUseLifecycleResult`, …). The returned values are unchanged.
