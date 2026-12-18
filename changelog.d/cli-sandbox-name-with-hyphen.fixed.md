**CLI: sandbox names with hyphens** — a sandbox command given a sandbox name
that contains a hyphen (`daytona sandbox exec primes-sum -- …`) no longer
reads the part after the hyphen as a region and fails with a 404 naming a
region that does not exist. A region is read only from a sandbox id
(`sbx_<id>-<region>`, the whole region after the first hyphen); any other
reference the API does not find as an id is looked up by name through sandbox
search, among sandboxes that are not deleted. An unknown name exits 5 with
`no sandbox with id or name "<name>"`, and a name that several sandboxes share
exits 2 and lists their ids. The Daytona MCP's sandbox tools still take
sandbox ids only.
