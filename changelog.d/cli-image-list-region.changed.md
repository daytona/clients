**CLI: `image list --region` filters by home region via search** sends
`region_ids` to `GET /images/search` instead of filtering client-side by
availability (`region_id` or `region_ids`). The flag now accepts comma-separated
region IDs and broader parent regions such as `earth`, and requires search
without falling back to `GET /images`.
