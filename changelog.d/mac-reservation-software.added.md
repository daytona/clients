**Mac reservation software** — a Mac reservation reports the software on its
Mac and the create options that Mac supports, which can differ between the
Macs of one organization. `MacReservation` has a new field, `software` /
`Software`; its type is the new `MacReservationSoftware`, with `version`,
`build_sha` / `buildSha` / `BuildSHA`, `built_at` / `builtAt` / `BuiltAt` and `features` / `Features`. A
create that names the reservation and uses an option that is not listed is
refused. An option this release does not know reads `unknown` and keeps its
name in `raw_features` / `rawFeatures` / `RawFeatures`. `software` is unset
unless the reservation is active and its Mac online. In the CLI, `reservation
get`, `create`, `renew` and `update` show `software_version`,
`software_build_sha`, `software_built_at` and `software_features`.
