**Python installs next to older dependencies** — the dependency floors no
longer follow the newest releases, so applications that still need older
libraries can install the SDK: `pydantic` 2.7 (was 2.14.3; 2.8 on Python 3.13
and 2.12 on 3.14, the first releases with wheels there) and, for the `otel`
extra, `opentelemetry-api` 1.27 (was 1.45.2); `anyio` 4.14.2 (was 4.16.0),
the first release with its TLS host-name fix. On Python 3.14 the SDK needs
`httpx` 0.25.1 and `httpcore` 1.0.8, the first releases that import there.
`typing-extensions` moves from 4.6 to 4.6.1, the oldest release any allowed
`pydantic` installs. CI now runs the suite on these floors too.
