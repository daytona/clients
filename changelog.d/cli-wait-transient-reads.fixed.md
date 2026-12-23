CLI: a sandbox wait sends a read again within `--timeout` when it fails with
503, 429 other than `LIMIT_EXCEEDED`, or no response, instead of exiting 1,
and while a start waits in the queue the sandbox is read a second or two
apart rather than every 200 ms.
