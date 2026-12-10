**Build-log URLs require HTTPS** — the Python, TypeScript and Go SDKs and the
CLI accept a discovered build-log URL only over `https`; plain `http` is
accepted for `localhost`, `127.0.0.1` and `[::1]` only. Any other URL is
refused before a request is sent to it (`BUILD_LOG_PROTOCOL_ERROR` in the
SDKs, `invalid build log URL` in the CLI). `daytona image logs` no longer
follows a redirect from the build-log endpoint, as the SDKs already did not.
