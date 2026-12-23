**`.v0`: sandbox snapshots can include memory** — with the 0.244.0 bundle,
`sandbox.create_snapshot()` / `sandbox.createSnapshot()` on `.v0` take an
optional include-memory flag (default false), sent to the API, so a VM
sandbox's snapshot can hold its memory.
