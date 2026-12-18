**CLI: sandbox names with hyphens** — a sandbox command given a sandbox name
that contains a hyphen (`daytona sandbox exec primes-sum -- …`), including the
generated `sandbox-…` name of a sandbox created without `--name`, no longer
reads the part after the hyphen as a region and fails with a 404 naming a
region that does not exist. A region is read only from a sandbox id (a UUID,
or `[sbx_]<id>` with an optional `-<region>` tag, the whole region after the
first hyphen); any other reference the API does not find as an id is looked up
by name through sandbox search, among sandboxes that are not deleted or being
deleted, and read again for about two seconds when nothing is found yet. An
unknown name exits 5 with `no sandbox with id or name "<name>"`, and a name
that several sandboxes share exits 2 and lists every id. A name shaped like a
sandbox id is read as an id, and without sandbox search a name is still
looked up as an id in every region. The Daytona MCP's sandbox tools still
take sandbox ids only.
