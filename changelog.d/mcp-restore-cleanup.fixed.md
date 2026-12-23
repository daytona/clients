**MCP snapshot restore cleanup when a call ends early** — Without API writes,
`sandbox_create` with `snapshot` deletes a restored sandbox whose secrets it
cannot admit. That cleanup now finishes, within its own time limit, when the
client cancels the call or disconnects during the check. When the restore's
answer is lost (a cancelled call, a connection failure, a 5xx or a 408), the
tool sends the restore again with the same idempotency key, which returns
the sandbox the first request may have restored, and checks it as usual; if
that also fails, the result says to find and delete the sandbox.
