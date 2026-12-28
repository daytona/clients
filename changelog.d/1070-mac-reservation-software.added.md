**Mac reservation software** — a Mac reservation reports the software on its
Mac and the create options that Mac supports, which can differ between the
Macs of one organization. `MacReservation` has a new field, `software` /
`Software`; its type is the new `MacReservationSoftware`, with `version` /
`Version`, `build_sha` / `buildSha` / `BuildSHA`, `built_at` / `builtAt` /
`BuiltAt` and `features` / `Features`. A
create that names the reservation and uses an option that is not listed is
refused. An option this release does not know reads `unknown` and keeps its
name in `raw_features` / `rawFeatures` / `RawFeatures`. `software` is unset
when the reservation is not active, when its Mac is offline, and when the API
does not report it; a Mac that has just stopped reporting can still show its last
report. In the CLI, `reservation get`, `renew`, `update` and a `create`
without `--count` or `--dry-run` show `software_version`,
`software_build_sha`, `software_built_at` and `software_features`.
