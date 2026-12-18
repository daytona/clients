**Sandbox MCP tool results without the request token** — The Sandbox MCP now
applies the Daytona MCP's result scrubbing to every tool result, successful or
failed: where file content, command output, a listing or a daemon error holds
the request's own sandbox token, the text, structured content and error-code
metadata show `[redacted]` instead. Both servers share one implementation of
this step.
