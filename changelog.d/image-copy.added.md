**One-time image copies** — Create an independent image in another project
in the same organization with an organization API key granting `copy:images`.
Use `images.create_copy` and `images.get_copy` in Python, `images.createCopy`
and `images.getCopy` in TypeScript, or `Images().CreateCopy` and
`Images().GetCopy` in Go. The CLI supports `daytona org copy-image --wait`.
