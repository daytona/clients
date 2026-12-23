**CLI: where `daytona upgrade` gets the TypeScript tool** — the help and
README now say that npx runs in the current directory, so it downloads the
tool from the registry npm is configured to use, which includes a registry set
in the project's `.npmrc`, or runs a matching `@daytona/upgrade` that is
already in the project's `node_modules`; uvx downloads the tool from PyPI.
