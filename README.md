# Daytona Clients

SDKs, generated API clients, and the CLI/MCP tools for [Daytona](https://www.daytona.io/).

> This is the `release/v0` branch with the **0.x** SDKs and CLI. The 2.x line lives on [`main`](https://github.com/daytona/clients/tree/main).

## Documentation

See the [Daytona documentation](https://www.daytona.io/docs) for guides, examples, and API reference material.

## Installation

These commands install the 0.x line. The 2.x SDKs are a new major version with breaking changes; see the [`main` branch](https://github.com/daytona/clients) for them.

### TypeScript

```bash
npm install @daytona/sdk@0
```

### Python

```bash
pip install "daytona<1"
```

### Ruby

```bash
gem install daytona -v '< 1'
```

### Go

```bash
go get github.com/daytona/clients/sdk-go
```

### Java

```kotlin
dependencies {
  implementation("io.daytona:sdk:x.y.z")
}
```

### CLI

The 0.x CLI installs as `daytona-v0`, side by side with the 2.x `daytona` CLI:

```bash
brew install daytonaio/cli/daytona-v0
```

Or download the binary for your platform from a `v0.x.y` [GitHub release](https://github.com/daytona/clients/releases). The release page lists it as `daytona-v0-cli-<version>-<os>-<arch>` (`.exe` on Windows), and it downloads as `daytona-v0-<os>-<arch>`. Linux and macOS can use the release's `install-v0.sh`; pass `--version 0.X.Y` to pick a release that has `daytona-v0-*` assets. Some 0.x releases name the binary `daytona-<os>-<arch>` instead.

On Windows, `install-v0.ps1` installs the newest 0.x release as `daytona-v0.exe` (set `$env:DAYTONA_VERSION` for a specific one):

```powershell
irm https://raw.githubusercontent.com/daytona/clients/release/v0/cli/install-v0.ps1 | iex
```

#### Verify the binary

Release binaries carry a [GitHub artifact attestation](https://docs.github.com/en/actions/security-for-github-actions/using-artifact-attestations) (SLSA build provenance). Verify a downloaded binary with the [GitHub CLI](https://cli.github.com/):

```bash
gh attestation verify ./daytona-v0-linux-amd64 --repo daytona/clients \
  --signer-workflow daytona/clients/.github/workflows/release.yaml
```

Verification matches the file's SHA-256 digest, so it works whatever the local file is named.

Verification fails with a 404 for a release that has no attestation, such as one published before attestations were introduced.

## Usage

```ts
import { Daytona } from '@daytona/sdk'

const daytona = new Daytona({ apiKey: process.env.DAYTONA_API_KEY })
const sandbox = await daytona.create()
const response = await sandbox.process.codeRun('print("Hello Daytona")')

console.log(response.result)
```

Set `DAYTONA_API_KEY` and optionally `DAYTONA_API_URL` before running examples or E2E tests.

## Raw credential environment warnings

The SDKs, CLI, and MCP sandbox-create tool warn when structured sandbox or
process environment inputs look like raw API keys, tokens, passwords, private
keys, or other credentials. Detection is provider-independent. Warnings contain
neither variable names nor values and do not remove values or block requests.
CLI and MCP warnings never write to stdout.

Use a [Daytona Secret](https://www.daytona.io/docs/en/secrets/) restricted to the
destination host for supported HTTPS-header authentication. For example, store
a GitHub token outside the sandbox as `github-token`, allow `api.github.com`,
and create with `secrets: { GITHUB_TOKEN: 'github-token' }` in TypeScript or
`secrets={"GITHUB_TOKEN": "github-token"}` in Python create parameters. Do not
also pass its raw value in `envVars` or `env_vars`. For incompatible
authentication flows, keep credentials outside the sandbox or use short-lived,
scoped credentials.

Detection combines credential-like names, recognizable key/token formats,
complete PEM private-key frames, and URLs containing authentication data.
Empty values, Secret placeholders, obvious dummy values, ordinary URLs, and
file paths are ignored. Metadata and public-key names do not trigger name-only
warnings; mislabeling a recognizable private credential does not make it safe.

### Detection limits

An arbitrary or transformed secret under an innocuous name can be missed,
including capabilities in URL paths or fragments. This advisory does not scan
shell source, uploaded files, image layers, or direct API requests, and it
does not protect secrets already exposed. Python's normal warning filters
apply, including warnings-as-errors.

## Development

```bash
yarn install
poetry install
bundle install
```

Common commands:

```bash
yarn generate:api-client
yarn build
yarn test
yarn docs
```

OpenAPI specs used for local client generation live in `openapi-specs/`. SDK reference docs are generated as MDX into `artifacts/sdk-docs/`.

## Contributing

See [CONTRIBUTING.md](./CONTRIBUTING.md) for contribution guidelines. Please keep changes scoped to SDKs, generated clients, CLI/MCP, examples, and client tooling.

## License

This repository uses a dual-license model. See [LICENSE](./LICENSE) for details.

- **CLI** (`cli/`): [AGPL-3.0](./cli/LICENSE)
- **Everything else** (SDKs, API clients, examples): [Apache-2.0](./LICENSE)
