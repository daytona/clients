**CLI: project and project-key commands take an organization API key** —
`daytona project list`, `get`, `create`, `update` and `use` and the `daytona
key` commands no longer refuse a static credential before sending it, so an
organization API key a service account owns can create projects and manage
their project API keys. When the platform refuses another API key there (a
project API key, or an organization API key no service account owns), the
401 hint says which credentials these commands take.
