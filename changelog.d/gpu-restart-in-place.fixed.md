**Restarting a GPU sandbox no longer waits forever** — a GPU sandbox that runs
in a virtual machine reboots in place: the API answers the restart with
`running` and the sandbox stays `started` throughout, so `restart()` (Python,
TypeScript), Go `Sandbox.Restart` / `Client.Restart` and
`daytona sandbox restart`, which waited to see the sandbox leave `started`,
ran out their whole budget although the reboot had finished. They now read the
restart's answer: for a reboot in place they wait until the sandbox's toolbox
answers again (the rebooted guest is up), asking at most every half second and
retrying a failure in transit with back-off within the same budget; a toolbox
that answers that the sandbox is not running is checked with one read of the
sandbox, and a reboot that failed raises `SandboxTerminalStateError` (Go
`*SandboxTerminalStateError`, CLI exit code 6) with the sandbox's state. A
stop and a start (`stopping`) wait as before. In the SDKs, an answer without a
`status` string is now a `BadRequestError` (source `SDK`) instead of a wait.
