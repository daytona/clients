**Fork of a paused sandbox of an unrecognized class** — Python
`fork(wait_seconds=…)`, TypeScript `fork({ waitSeconds })` and Go `Fork` now
end the wait at `paused` or `stopped` when the source is paused and its class
is one this SDK does not recognize. Before, the wait looked only for
`stopped`, and a memory fork that stays `paused` spent the whole wait budget.
