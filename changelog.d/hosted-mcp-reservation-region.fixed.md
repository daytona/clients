**Hosted MCP reservations in every region** — on the hosted MCP server,
`get_reservation`, `update_reservation` and `create_macos_sandbox` with a
`reservation` and no `region_id` now reach a Mac reservation in any region.
They answered `404` for a reservation outside the default Mac region. The
server reads the reservation's region from the reservation list and sends it
as `x-daytona-region`.
