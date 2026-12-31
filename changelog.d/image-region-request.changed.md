**Image builds and imports send the builder's region as
`builder_sandbox.region_id`** — nothing to change in your code. An API older
than this field refuses an import or build that names a region, and every
build that uploads its files first (SDK builds with local files or a build
context, CLI contexts over 64 MiB), with or without a region. The exception is
`daytona image build` with a context up to 64 MiB: such an API accepts it, but
builds in the default region instead of the one you chose. Image requests also
say in the `X-Daytona-Deprecated` header whether a deprecated region option
was used.
