**TypeScript: unknown `networkPolicy` keys** — an inherited enumerable key or a
symbol key in `networkPolicy` (create and `updateNetworkPolicy`) is refused
with `BadRequestError`, as for options objects, instead of being dropped
silently.
