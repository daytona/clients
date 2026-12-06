**`.v0` dependency ranges** — the Python `v0-sdk` extra accepts `httpx` 0.29,
`obstore` 0.12, every `aiofiles` 25 release and `Deprecated` 2 and 3, and its
floors drop to `typing-extensions` 4.6.1, `python-dateutil` 2.8.2, `aiohttp`
3.14.4 and `aiohttp-retry` 2.8.3; each requirement is capped below its next
major (the next minor for a 0.x project). It now needs `python-socketio` 5.2.1
(the first release the event socket works with) and OpenTelemetry 1.28. The
TypeScript package declares `@opentelemetry/resources` and
`@opentelemetry/otlp-exporter-base` as `^3.1.1` / `^0.301.2` instead of exact
versions.
