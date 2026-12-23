**MCP snapshot restore check when a call ends early** — Without API writes,
`sandbox_create` with `snapshot` checks the secrets a restore brings and
deletes a restored sandbox whose secrets it cannot admit. A client that
cancels the call or disconnects no longer stops that check or the delete:
they keep the call's time limit, and the delete has a time limit of its own.
When the restore's answer is lost (a cancelled call, a connection failure, a
408 or a 5xx other than 503), the tool sends the restore again with the same
idempotency key, which returns the sandbox the first request may have
restored, and checks it as usual. The repeat may outlast the call's own time
limit, since the platform can hold it as long as the first request, and a
repeat whose answer is lost too is sent once more; if none of them is
answered, the result says to find and delete the sandbox.
