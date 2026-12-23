**CLI sandbox waits survive transient read failures** — a sandbox wait
(including the lookup `sandbox wait` starts with and the read that ends an
in-place restart) sends a read again within `--timeout` when it fails with 503, 429 other than
`LIMIT_EXCEEDED`, or no response, instead of exiting 1, after a pause
doubling from 1 s to 10 s or the server's retry hint when that is longer (a
`Retry-After: 0` no longer sends the reads back to back). While a start
waits in the queue the sandbox is read with 1 s initial spacing, then every
2 s, rather than every 200 ms. A 429's message gives the delay from the
body's retry hint or its `Retry-After` header.
