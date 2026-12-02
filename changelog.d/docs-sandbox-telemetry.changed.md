**Telemetry from code in a sandbox** — the SDK and CLI READMEs explain how a
program running in a sandbox opts in to sending its own OpenTelemetry data:
point its exporter at `DAYTONA_OTEL_ENDPOINT` with
`OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf` (uncompressed protobuf only). The
sandbox's own signals need no setup, and the SDKs' client-side tracing
(`otel_enabled` / `otelEnabled`) is a separate setting.
