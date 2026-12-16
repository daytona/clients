**`otelPackagesDir` for `.v0` (TypeScript)** — `new Daytona({ otelEnabled:
true, otelPackagesDir })` passes an absolute directory to the bundled 0.x
client, which also loads its OpenTelemetry packages from that directory's
`node_modules` (and those of its parents). It is tried after the SDK's own
location and before the app's entry script, so it does not override a copy
installed with the SDK. Set it, for example to `import.meta.dirname`
(`__dirname` in CommonJS), when a bundle does not keep the SDK's location and
is started by a launcher in another directory, such as a function runtime or a
process manager. It is read
only from the configuration object; a relative path is a `BadRequestError`
when `.v0` is first used. The v2 client does not use it.
