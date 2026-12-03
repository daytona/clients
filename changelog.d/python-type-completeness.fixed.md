**Python public type completeness** — the client's service attributes
(`images`, `snapshots`, `volumes`, `secrets`, `registries`, `reservations`,
`mac_models`) and the computer-use sub-services (`mouse`, `keyboard`,
`screen`, …) are annotated, so type checkers no longer infer partially
unknown types for the handles and services that use them: `pyright
--verifytypes daytona --ignoreexternal` reports 99% instead of 93%. CI now
holds the score and the remaining gaps to a committed baseline.
