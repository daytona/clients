**Image list region filter** adds home-region filtering across the SDKs and
CLI. Python (`images.list()` and `images.iter()`), TypeScript (`images.list()`
and `images.iter()`), and Go (`Images.List()` and `Images.ListAll()`) accept
region filters that query `GET /images/search` with `region_ids`. In the CLI,
`daytona image list --region` now sends `region_ids` to `GET /images/search`
for server-side home-region filtering (supporting comma-separated regions and
broader parent regions such as `earth`) instead of client-side availability
filtering, and requires search without falling back to `GET /images`.
