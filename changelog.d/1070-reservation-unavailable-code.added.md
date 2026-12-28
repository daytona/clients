**`RESERVATION_UNAVAILABLE` error code** — the SDKs recognize the API's
`RESERVATION_UNAVAILABLE` (HTTP 409): the Mac of the reservation a macOS create
names is not starting sandboxes at the moment, and another Mac of the
organization can take the create without the reservation. Python and TypeScript
raise it as `ConflictError`, as before, and now list it in `codes`; in Go, match
`ErrReservationUnavailable`.
