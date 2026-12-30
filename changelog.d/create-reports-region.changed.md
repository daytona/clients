**Region right after a create** — A sandbox handle returned by a create
(`create`, `create_from_snapshot` / `createFromSnapshot` /
`CreateFromSnapshot`, `create_macos` / `createMacos` / `CreateMacOS`,
`create_gpu` / `createGpu` / `CreateGPU` and the build creates) reports the
region the API reports for the sandbox, from the create response's
`region_id`, instead of the region the create asked for (such as `earth`).
An API that does not send it leaves the earlier behavior: the requested region,
else the region tag of the sandbox id. Requests still follow the sandbox id,
and event streams follow the id's region tag; only an id without a region tag
uses the reported region for its event stream.
