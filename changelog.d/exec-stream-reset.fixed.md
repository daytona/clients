**Command output streams that reset** — in the Go SDK, `Exec`, session runs and
`RunCode` with output writers or callbacks now resume the output stream from
its last cursor when the connection drops (a reset, a stream cut before its
end, or a retryable HTTP status), up to three times in a row without new
events, and report the process result instead of failing. In the CLI,
`sandbox exec` and `sandbox session exec` do the same, then wait for the
process and read the rest of its output by pages if the stream keeps dropping;
when a run still fails after starting, the error's hint names the process for
`sandbox process wait` and `sandbox process logs`.
