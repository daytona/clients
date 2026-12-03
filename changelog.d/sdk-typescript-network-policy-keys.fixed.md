**TypeScript: unknown `networkPolicy` keys** — an unknown inherited enumerable
key or an enumerable symbol key in `networkPolicy` (create and
`updateNetworkPolicy`) is refused with `BadRequestError`, as for options
objects, instead of being dropped silently. An inherited known key is still
read.
