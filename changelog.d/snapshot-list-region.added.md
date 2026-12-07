**Snapshot list region filter:** filter snapshots by home region across the
SDKs and CLI. Python (`snapshots.list()` / `snapshots.iter()`), TypeScript
(`snapshots.list()` / `snapshots.iter()`), and Go (`Snapshots.List()` /
`Snapshots.ListAll()`) support filtering snapshots by home region, and the CLI
adds `daytona snapshot list --region` (comma-separated for multiple regions). A
broader region such as `earth` matches every region inside it, and region
filtering requires the search route.
