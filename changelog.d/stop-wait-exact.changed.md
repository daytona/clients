**`stop()` holds its status read while the sandbox is stopping** — once a read
or an event has shown `stopping`, the stop's wait asks the server to hold each
status read until `stopped` (`wait_exact=stopped`) instead of the loose
`wait=stopped`, which the server answers at once while the sandbox is still
stopping. A stop that takes a few seconds now costs one held read where it
used to cost one read every 200 ms. Python, TypeScript and Go.
