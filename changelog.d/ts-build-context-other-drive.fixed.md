**TypeScript build context on Windows** — a Dockerfile or ignore file in a
build context directory that resolves to another drive or network share is
now refused with `BadRequestError`, as one that resolves outside the context
on the same drive is.
