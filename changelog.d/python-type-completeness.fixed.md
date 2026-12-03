**Python public type completeness** — the client's service attributes
(`images`, `snapshots`, `volumes`, `secrets`, `registries`, `reservations`,
`mac_models`), the computer-use sub-services (`mouse`, `keyboard`, `screen`,
…) and the wire models' `model_config` are annotated, so type checkers no
longer infer partially unknown types for the handles, services and results
that use them: `pyright --verifytypes daytona --ignoreexternal` reports 100%
instead of 93%. CI holds it there.
