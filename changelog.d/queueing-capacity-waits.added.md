**Queue timeouts and queue state** — `start()`, `resume()` and `restart()`
take an optional queue timeout (Python `queue_timeout_seconds`, TypeScript
`queueTimeoutSeconds`, Go `QueueTimeout`; CLI `--queue-timeout`), sent only
when given, bounding how long the start waits for capacity; image builds take
`create_timeout_seconds` (TypeScript `createTimeoutSeconds`, Go
`CreateTimeout`; CLI `--create-timeout`) for their wait for a builder.
Sandboxes report `start_pending`, `last_error` (`QUEUE_TIMEOUT`) and
`start_timeout_at`; images report `build_started_at` and `queue_wait_seconds`;
organization limits report `sandboxes.queued`, work waiting for admission
apart from `sandboxes.concurrent`. Mac reservations report `term_days`, and
the GPU types list `rtx-pro-6000`. A
refusal's `Retry-After` header now fills the error's public retry hint
(Python `retry_after_seconds`, TypeScript `retryAfterSeconds`) when the body
carries none.
