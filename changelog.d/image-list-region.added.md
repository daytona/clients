**Image list region filter** adds home-region filtering to Python
(`images.list()` and `images.iter()`), TypeScript (`images.list()` and
`images.iter()`), and Go (`Images.List()` and `Images.ListAll()`). The filter
sends `region_ids` to `GET /images/search`, expands broader regions such as
`earth` server-side, and requires search without falling back to `GET /images`.
