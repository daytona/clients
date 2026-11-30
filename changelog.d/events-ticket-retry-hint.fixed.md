**Events ticket retries honour the server's retry hint** — when a request for
an events ticket is refused with a retry hint (HTTP 429 with `Retry-After`, or
`retry_after_seconds` / `retryAfterMs` in the body), Python and TypeScript wait
for the hint, capped at 30 seconds, before the next attempt, instead of
retrying within a fraction of a second; a third failure in a row still pauses
the events socket for 60 seconds, as before. Waits do not wait for the hint:
those pending when the request is refused, and those that start during the
pause, read the sandbox state from the API until they end. In TypeScript, such
a read that is itself rate-limited waits for its retry hint too, within the
wait's budget.
