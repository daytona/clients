**Image and snapshot regions** — the Daytona API will stop returning
`region_id` and `region_ids` for images and snapshots, so `region` and
`available_in` / `availableIn` / `AvailableIn` on `Image` and `Snapshot` are
deprecated. To choose where a sandbox runs, set the region when you create it.
If you chose a region when you made the image or snapshot, keep that value and
use it. **Upgrade before the API stops returning them:** from this release on,
the Python, TypeScript and Go SDKs, the CLI and its MCP server read images and
snapshots without these fields (`region` is then empty, and `available_in` is
an empty tuple, array or nil slice). Earlier 2.x releases will fail to read
images and snapshots, and their MCP `sandbox_create` will fail for a registry
image. CLI JSON and YAML output will lose the two fields when the API does.
