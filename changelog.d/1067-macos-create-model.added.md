**Mac model for a macOS create that buys a reservation** — with
`reservation="new"` / `reservation: 'new'` / `Reservation: "new"`,
`create_macos()` / `createMacos()` / `CreateMacOS` take `model`
(`CreateMacOSOptions.Model` in Go), the Mac model to buy instead of the
cheapest available one that fits. It is refused before any request without
`reservation="new"`, as `auto_renew` is, and so is a blank one in Python,
TypeScript and the CLI (Go omits an empty `Model`). The CLI adds
`sandbox create-macos --model`.
