# Changelog

All notable changes to the Daytona SDKs (Python [`daytona`](https://pypi.org/project/daytona/)
and TypeScript [`@daytona/sdk`](https://www.npmjs.com/package/@daytona/sdk)) are documented here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and the SDKs follow [Semantic Versioning](https://semver.org/) — see
[VERSIONING.md](docs/VERSIONING.md). Both SDKs share a version line and are released
together.

This file has no release sections. Each 2.x release that publishes the CLI
lists its changes in its
[GitHub Release](https://github.com/daytona/clients/releases) notes, rendered
from the fragments under [`changelog.d/`](changelog.d/) added since the
previous release. For a release up to 2.23.0, print the same notes by
running this checkout's `scripts/release-notes.sh X.Y.Z` inside a worktree of
its tag (`git worktree add /tmp/vX.Y.Z vX.Y.Z`). See
[RELEASING.md](docs/RELEASING.md) and
[`changelog.d/README.md`](changelog.d/README.md).
