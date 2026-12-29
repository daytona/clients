**Image `region` option** — `region` on `images.build()`,
`images.build_from_context()` / `images.buildFromContext()` and
`images.pull()` (Go `BuildImageOptions.Region`), and `--region` or a top-level
`region_id` in `--file` on `daytona image create` and `daytona image build`,
are deprecated: use the builder's region (`builder_sandbox` / `builderSandbox` /
`BuilderSandbox`, `--builder-region`, `builder_sandbox.region_id`). They keep
working. Python raises a `FutureWarning` at the calling line, TypeScript in
Node.js emits one `DeprecationWarning` process warning per process, and the CLI
prints one line on stderr per command.
