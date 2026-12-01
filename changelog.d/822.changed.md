**Sandbox waits read nothing while the events stream works** — `wait()`,
the lifecycle methods (`start()`, `stop()`, `pause()`, `resume()`,
`restart()`, `delete()`) and the create and fork waits (Python, TypeScript and
Go) no longer read the sandbox over HTTP while the sandbox events stream is
connected: the early per-wait status reads are gone. A terminal state the
stream reports (`error`, `destroying`), or a state it already held when the
wait began, is confirmed by subscribing the sandbox again, and the snapshot
that answers decides. A bounded wait subscribes once more when min(15 s, a
quarter of the budget) is left, and reads the sandbox once, inside the budget,
only if the stream then sends nothing for min(10 s, half the budget left). The
stream is pinged after 5 s of silence and replaced when no frame follows
within 10 s; its waits stay registered. When no stream can decide (events off
with `DAYTONA_SANDBOX_EVENTS=0`, the stream unavailable, or three connects in
a row failed), the client's waits are read together with
`GET /sandboxes/batch-wait`: at most 200 sandboxes per request, under the
API's query-string limit, never mixing sandboxes of two event endpoints, held
for the waits' target state and repeated at most once a second (every 2 s
while nothing changes), with a shared pause on a 429 or 503 retry hint. A
sandbox such a read omits is not found (a `delete()` is then done), unless the
response says some endpoints could not be read: then it is read again in the
next round. A batch request that fails is a failed read, never a missing
sandbox. A stream whose ticket is refused with 429 is retried after the
server's hint, without counting as a failed connect. 1,000 waits on a working
stream now cost no sandbox reads; without a stream, 5 requests per round
instead of 1,000. The macOS `start()` / `resume()` read after the target state
is unchanged. Waits on a closed client raise `ClientClosedError` (the Python
and TypeScript events hub used to raise `ServiceUnavailableError`).
