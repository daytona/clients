**Image build history** — `images.list_builds(image)` / `iter_builds(image)`
(Python), `images.listBuilds(image)` / `iterBuilds(image)` (TypeScript) and
`Images().ListBuilds` / `ListBuildsAll` (Go) list an image's builds, newest
first, by the image's id or name, and an image built from a Dockerfile
reports its newest build as `last_build` / `lastBuild` / `LastBuild` (absent
for other images; in list results it can briefly lag the newest build). Each
`ImageBuild` carries its status (`running`, `succeeded`, `failed`), who caused
a failure (`build_command`, `build_deadline`, `image_too_large` or
`platform`), its error, the builder's CPU and memory, its region, start and
end times, duration, and whether and how it is charged; values a later API
adds read `unknown`, with the API's value on `raw_status` / `raw_cause` /
`raw_charge_status` (Python), `rawStatus` / `rawCause` / `rawChargeStatus`
(TypeScript) and `RawStatus` / `RawCause` / `RawChargeStatus` (Go).
