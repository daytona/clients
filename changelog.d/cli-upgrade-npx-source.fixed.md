**CLI: where `daytona upgrade` gets the TypeScript tool** — the help and
README now say that npx runs in the current directory, so the project there
decides where the tool comes from: npx downloads it from the registry npm is
configured to use, which includes a registry set in that project's `.npmrc`,
or runs a matching `@daytona/upgrade` that is already in its `node_modules`.
uvx downloads the tool from the package index uv is configured to use (PyPI by
default).
