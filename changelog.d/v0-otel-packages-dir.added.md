**`otelPackagesDir` for `.v0` (TypeScript)** — `new Daytona({ otelEnabled:
true, otelPackagesDir })` passes an absolute directory to the bundled 0.x
client, which also loads its OpenTelemetry packages from that directory's
`node_modules` (and those of its parents). Set it, for example to `__dirname`,
when a bundle does not keep the SDK's location and runs from another
directory, such as under a function runtime or a process manager. It is read
only from the configuration object; a relative path is a `BadRequestError`
when `.v0` is first used. The v2 client does not use it.
