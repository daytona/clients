**MCP snapshot restore check when a call ends early** — Without API writes,
`sandbox_create` with `snapshot` checks the secrets a restore brings and
deletes a restored sandbox whose secrets it cannot admit. A client that
cancels the call or disconnects no longer stops that check or the delete:
they keep the call's time limit, and the delete has a time limit of its own.
When the restore's answer is lost (a cancelled call, a connection failure, a
408 or a 5xx other than 503), the tool sends the restore again with the same
idempotency key, which returns the sandbox the first request may have
restored, and checks it as usual; a refusal of that repeat is reported as it
is, and any other failure says to find and delete the sandbox.
