**Python installs next to older dependencies** — the dependency floors are now
the oldest releases the test suite passes on, so applications that still need
older libraries can install the SDK: `pydantic` 2.7 (was 2.14.3; 2.8 on Python
3.13 and 2.12 on 3.14, the first releases with wheels there), `anyio` 4.14.2
(was 4.16.0) and, for the `otel` extra, `opentelemetry-api` 1.27 (was 1.45.2).
CI now runs the suite on these floors as well as on the latest releases.
