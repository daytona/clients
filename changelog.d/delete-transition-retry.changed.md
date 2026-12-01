**Image and snapshot deletes retry while sandboxes are still being deleted** —
`images.delete()` and `snapshots.delete()` (Python and TypeScript), Go
`Images.Delete` / `Snapshots.Delete` and `daytona image delete` /
`daytona snapshot delete` retry `409 SANDBOX_TRANSITION_IN_PROGRESS` for up to
30 seconds, honouring its retry hint, as fork, image capture and snapshot
creation already do. The API sends that code when the only sandboxes still
referencing the artifact are being deleted, which is common right after
deleting a sandbox. A plain `CONFLICT` (a live sandbox still uses the
artifact) is not retried.
