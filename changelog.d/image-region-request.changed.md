**Image builds and imports send the builder's region in its new API field** —
the Python, TypeScript and Go SDKs, the CLI and the MCP server's
`sandbox_create` send the region an image is built or imported in as
`builder_sandbox.region_id`, no longer as a top-level `region_id`. The options
and flags you pass do not change. An API version that does not know
`builder_sandbox` refuses the request with an error instead of building in
another region. The build or import request also sends an
`X-Daytona-Deprecated` header: `image-region` when the deprecated `region`
option, `--region` flag or top-level `region_id` file field was used, `none`
otherwise. `daytona image list --region` sends `artifact-region-filter` once
per command. The header lets Daytona tell who still uses the deprecated names.
