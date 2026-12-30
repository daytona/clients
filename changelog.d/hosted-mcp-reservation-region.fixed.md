**Hosted MCP reservations outside the default Mac region** — on the hosted
MCP server, `get_reservation`, `update_reservation` and `create_macos_sandbox`
with a `reservation` and no `region_id` answered `404` for a reservation
outside the default Mac region. The server now sends the region that the
reservation list names as `x-daytona-region`. To read or change a reservation
that the list leaves out (one that ended more than 30 days ago), the server
tries each macOS region in `GET /regions`.
