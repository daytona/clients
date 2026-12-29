**Choose the region an image is built in on its builder** — `images.build()`,
`images.build_from_context()` / `images.buildFromContext()` and
`images.pull()` take the region their build or import runs in as
`builder_sandbox={"region": "<region>"}` in Python,
`builderSandbox: { region: '<region>' }` in TypeScript and
`BuilderSandbox: daytona.BuilderSandbox{Region: "<region>"}` in Go's
`BuildImageOptions`. `daytona image create` and `daytona image build` take
`--builder-region`, or `builder_sandbox.region_id` in `--file`. It accepts the
regions the older `region` option does, and naming two different regions is
refused before any request. `create_from_build()` / `createFromBuild()` /
`CreateFromBuild` keep one `region` for the builder and the sandbox.
