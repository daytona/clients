**Hosted MCP reservations outside the default Mac region** — on the hosted
MCP server, `get_reservation`, `update_reservation` and `create_macos_sandbox`
with a `reservation` and no `region_id` answered `404` for a reservation
outside the default Mac region. The server now sends the region that the
reservation list names as `x-daytona-region`. For a reservation the list
leaves out (one that ended more than 30 days ago, or one in a region whose
list read failed), the server tries each macOS region in `GET /regions`. When
a lookup read fails, the result or error says that the region could not be
read.
