**Path segments** — the Python and TypeScript SDKs send the events region as
one percent-encoded path segment, in the ticket request and in the socket URL,
as the Go SDK does; a region that is blank, `.` or `..` mints no ticket and
its waits use the batched reads. The Python SDK percent-encodes the sandbox id
appended to a toolbox URL without a placeholder, and the TypeScript network
policy and secrets methods encode the sandbox id as every other sandbox route
does.
