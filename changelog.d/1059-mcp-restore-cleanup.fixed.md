**MCP snapshot restore check when a call ends early** — Without API writes,
`sandbox_create` with `snapshot` checks the secrets a restore brings and
deletes a restored sandbox whose secrets it cannot admit. A client that
cancels the call or disconnects no longer stops that check or the delete:
the check keeps the call's time limit, and the delete has a time limit of its
own. When the restore's answer is lost (a cancelled call, a connection
failure, a 408 or a 5xx other than 503), the tool sends the restore again
with the same idempotency key, which returns the sandbox the first request
may have restored, and checks that sandbox with a time limit of its own. The
repeat may outlast the call's own time limit, since the platform can hold it
as long as the first request, and a repeat whose answer is lost too is sent
once more. If no repeat returns the sandbox, or the check or the delete
cannot be completed, the call fails with `SECRET_CLEANUP_FAILED` and says to
run `sandbox_list` and delete the sandbox.
