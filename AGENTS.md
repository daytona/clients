# AGENTS.md

Instructions for AI agents (and humans) working in this repository: the
Daytona Python SDK (`daytona`), TypeScript SDK (`@daytona/sdk`), Go SDK
(`go.daytona.com/sdk/v2`) and the `daytona` CLI.

**If `AGENTS.local.md` exists in the repository root, read it first; it
overrides this file.** It is git-ignored and never committed.

## Who this file is for

This repository is public and takes contributions from anyone. Everything
below works with what is in the repository plus, optionally, a Daytona account:

- **Live checks gate on credentials, not on who you are.** When
  `DAYTONA_API_KEY` (and `DAYTONA_V2_API_URL`, for a deployment other than the
  default) are set, run the live suites (`./e2e/run.sh`) for changes that
  alter behaviour against the server; when they are not set, skip them and say
  so in the PR. Never ask a contributor for credentials, and
  never paste a key, an endpoint that is not public, or a request trace into an
  issue, a PR, a commit message or a workflow input.
- **Contract files come from maintainers.** `contract/` is refreshed by
  maintainers when the platform changes. A change that needs new or different
  API surface is a feature request to the platform: open an issue describing
  the need; do not hand-edit the contract to invent it.
- **Keep it public.** Commits, PRs, issues, code and docs here describe the
  SDKs and the CLI only. Do not name or link non-public systems, repositories,
  hostnames, deployments or internal tickets.

## Secret scanning — enable the hooks before your first commit

Every clone and every worktree runs `scripts/secret-scan.sh install` once,
before its first commit. It downloads the pinned gitleaks (checksum-verified,
stored under the clone's `.git/`; on a platform without a published build it
uses a gitleaks you put on `PATH`) and points this worktree's
`core.hooksPath` at `.githooks/`. Hooks from the path it replaces keep running.
The setting is per worktree (`extensions.worktreeConfig`), so a clone-wide
write by another tool (husky's `postinstall` on the 0.x line) cannot switch
the scan off; worktrees added later from an installed main worktree inherit
it (git 2.37+), which also means a 0.x worktree added from there runs no
husky hooks. Scans need git 2.36 or later.

- `pre-commit` scans the staged changes; `pre-push` scans the commits the
  remote does not have yet (merge commits included), which catches commits
  made before the hooks were enabled. The `Secret scan` workflow runs the same scan on every pull request
  and on pushes to `main`. The rules are `.gitleaks.toml`:
  the gitleaks defaults plus Daytona API keys, organization keys, sandbox
  tokens and invitation tokens.
- **Never bypass a block** (`--no-verify`, removing the hooks path, editing
  the rules to fit your change). Remove the secret instead — read it from an
  environment variable. A secret that was pushed or shared anywhere is leaked:
  say so, so it can be rotated; rewriting history does not un-leak it.
- A false positive (a fabricated fixture, a documented example) gets a
  `gitleaks:allow` comment on that line or an exact-value `[[allowlists]]`
  entry in `.gitleaks.toml` with its reason, never a file- or rule-wide one.
  Test credentials are built at run time where possible
  (`scripts/secret-scan_test.sh` shows how).
- Patterns that must not be published (non-public hostnames or project
  names) belong in `info/gitleaks-private.toml` under the clone's common git
  directory (`git rev-parse --git-common-dir`; `.git/info/` in the main
  worktree), a complete gitleaks config that every scan in every worktree of
  that clone also runs, with no `gitleaks:allow` exception. It is never
  committed.
- Changing `scripts/secret-scan.sh`, `.githooks/` or `.gitleaks.toml`: run
  `bash scripts/secret-scan_test.sh`.

## Repository layout

| Path | What |
|---|---|
| `sdk-python/` | `daytona` (module `daytona`) — root client + `daytona.v2` + `daytona.v0` (bundled at publish) |
| `sdk-typescript/` | `@daytona/sdk` — root client + `/v2` + `/v0` (bundled at publish), ESM + CJS |
| `sdk-go/` | `go.daytona.com/sdk/v2` — flat public package `daytona`; generated wire types in `internal/gen/`, live tests in `e2e/` |
| `cli/` | the `daytona` CLI (Go) |
| `mcp/` | Apache-2.0 shared sandbox MCP tools, module `github.com/daytona/clients/mcp/v2` |
| `contract/` | the machine-readable API contracts the SDKs and the CLI are built against |
| `scripts/` | v0 bundling (+ the `scripts/v0-sdk-version` pin), release helpers, the changelog tool, the AX evals harness (`scripts/ax-evals/`) |
| `changelog.d/` | changelog fragments, one per user-visible change (see below) |
| `examples/` | runnable examples for both SDKs |
| `upgrade/` | `daytona-upgrade`, the 0.x → 2.x migration tool (npm + PyPI) |
| `e2e/` | live end-to-end suites, `e2e/run.sh` (need `DAYTONA_API_KEY`) |
| `docs/` | release and versioning policy, contribution prep, `adr/` (architecture decision records) |

## PARITY CONTRACT (the rule that matters)

Any feature or fix lands in Python and TypeScript in the same PR, with tests in
both, plus one or more changelog fragments under `changelog.d/`. Naming follows
each language: Python `snake_case` ↔ TS `camelCase`. One deliberate difference in
the root config's v0 routing: Python forwards `connection_pool_maxsize` to
`d.v0`, TypeScript keeps `connectionPoolMaxsize` v2-only, because the 0.x
TypeScript SDK has no pool-size setting (`ROOT_CONFIG_ROUTING` in both SDKs
records it). Another: TypeScript `get()`, `create*()` and `fork()` take
`autoDelete` (dispose the sandbox with `await using`); Python has no
counterpart, because its handles have no disposal hook. `ImageBuilder`
local files (`add_local_file` / `addLocalFile` and the rest, ADR 0006) need a
file system: TypeScript raises `NotSupportedError` for them outside Node.js.
TypeScript's config also has `otelApi` (the caller's
`@opentelemetry/api` module, for bundled browser apps), which Python, whose
OpenTelemetry package is a plain import, does not need, and the v0-only
`otelPackagesDir` (an absolute directory the bundled 0.x client also loads its
OpenTelemetry packages from, through its `node_modules` and those of its
parents, after the SDK's own location and before the entry script's; read
only from the config object, never the environment; refused before v0 loads
when relative), which
Python's 0.x client, importing them as usual, has no counterpart for. Both roots copy the config's fields once, when the client is
built (TS `snapshotConfig`, Python `_snapshot_config`): later edits to the
caller's object have no effect, and URL fields are refused before and after
the copy (a getter or property could otherwise add one while it is read).
Another deliberate difference, in compressed response bodies: a body cut short
on the wire is caught by `Content-Length` / chunked framing in both SDKs, but
incomplete compressed data inside a complete HTTP message is refused by Python
(`ConnectionError`; it decodes itself) and passed through by TypeScript, whose
runtimes decode it and accept it.
Text reads of invalid UTF-8 raise `BadRequestError` in every SDK; in Python
it is the subclass `TextDecodeError`, which is also a `UnicodeDecodeError`
with the decoder's fields, because Python's `read_text` raised the decoder's
error before. TypeScript has no counterpart: its decoder threw a plain
`TypeError`, which an SDK error class (one prototype chain, `Error`) cannot
also be, and which carried no decoder fields. Go's `ReadText` already
returned `ErrBadRequest`.
Cancelling a command, code run or git remote call: TypeScript takes a
`signal` and rejects with `DaytonaError` 499 `REQUEST_CANCELLED` (source
`SDK`, the signal's reason as `cause`; `src/v2/abort.ts`), where Python
lets the caller's task cancellation propagate as `asyncio.CancelledError`, and
Go returns an SDK `*Error` wrapping `context.Canceled` (`errors.Is(err,
context.Canceled)`). In every SDK the sandbox-side operation keeps running.

**Go follows the same 2.x contract** (operations, wire requests, validation,
errors and waits). Applicable features and fixes land in Go with tests in the
same PR; otherwise the PR explains the difference and links a tracked issue.
Use Go's language conventions (`context.Context`, `time.Duration`, owned
structs and `errors.Is` / `errors.As`), documented in
[`sdk-go/DEVELOPMENT.md`](sdk-go/DEVELOPMENT.md). Go has one flat package and
no bundled v0 namespace; the 0.x SDK remains a separate module.
Go's transport speaks HTTP/2 where the server offers it, so its `do` sends an
ordinary read (a GET with no body, no call-specific `Timeout`, no `OnSend`,
not a `Transfer`) again after an HTTP/2 stream reset with `INTERNAL_ERROR` or
`REFUSED_STREAM`: at most three attempts with the page reads' pauses, inside
one request deadline and the caller's context deadline (`stream_reset.go`). A
page read leaves that to its walk, so a page keeps at most three reads. Python,
and TypeScript on Node.js, Bun and Deno, speak HTTP/1.1, which has no stream
resets; in browsers fetch hides the protocol and the cause of a failure.
For `sandbox.mcp.endpoint`, Go's `MCPEndpointOptions.TTL` of 0 keeps the server
default; Python and TypeScript instead omit the option and refuse an explicit 0.

Versions are NOT bumped per PR, nor anywhere else in git: the tracked
`version` fields in `sdk-python/pyproject.toml`, `sdk-typescript/package.json` and
`sdk-typescript/src/version.ts` are placeholders, overwritten in the publish run
([RELEASING.md](docs/RELEASING.md), [VERSIONING.md](docs/VERSIONING.md)).

**Changelog fragments.** Never edit `CHANGELOG.md` for unreleased work — it
has no `Unreleased` section. Add `changelog.d/<PR>.<type>.md`,
`<PR>-<slug>.<type>.md` (several bullets of one type in one PR) or
`<slug>.<type>.md` (PR number not known yet), one bullet's markdown per file,
no leading `- `. Rules: [`changelog.d/README.md`](changelog.d/README.md);
check: `python3 scripts/changelog/assemble.py check --dir changelog.d`.

**One error hierarchy, by construction.** Status-level bases → source-code
subclasses; each SDK carries a codes catalog (`_codes.py` behind the public
read-only `daytona.v2.codes`; `codes.ts`, exported as the `codes` namespace)
holding one catalog per error source declared in the contracts plus the shared
generic table, dispatched on `(source, code)`. Drift tests per SDK hold those
catalogs to the committed contract: `contract/api-openapi.json`,
`contract/toolbox-openapi.json`, `contract/proxy-errors.json` and
`contract/router-errors.json` — a new code on any source (including its
per-code `extras`) fails both suites until both SDKs learn it.

**Route drift.** Both suites check that every hard-coded route literal in the
SDK source (`transport.get('/…')`, `RequestSpec("GET", "/…")`, templated
segments normalized to `{param}`) resolves to exactly one operation in
`contract/{toolbox,api}-openapi.json`, and that every toolbox operation is
either called or on a small allow-list with a reason (an allow-listed route
the SDK does call fails as stale).

## The contract artifacts — `contract/`

| File | What |
|---|---|
| `contract/api-openapi.json` | the Daytona API surface |
| `contract/toolbox-openapi.json` | the client-callable in-sandbox toolbox surface, including the complete error-code catalog (`components.schemas.ErrorCode` + the `x-daytona-error-codes` / `x-daytona-generic-codes` status metadata) |
| `contract/proxy-errors.json`, `contract/router-errors.json` | the error catalogs of the toolbox proxy and the API router |
| `contract/sandbox-events-protocol.json` | the sandbox state events WebSocket protocol, as example frames both SDKs' event hubs are tested against |
| `contract/relay-mac-vectors.json` | the API's relay MAC test vectors (secret, inputs, expected `X-Daytona-Relay` header), which the Daytona MCP's relay signer (`cli/internal/mcp/relay`) is tested against |

- **Never hand-edit these files.** Maintainers refresh them from the platform.
  New surface appearing in the contract does **not** need immediate SDK
  exposure — unexposed spec is fine. Surface the SDKs already ship does not
  break; if a drift test fails without an SDK change, treat it as a bug and
  flag it.
- **They carry what is deployed.** The automated contract refresh publishes
  a file only once production runs the build it comes from. The
  `Contract deployed` check (`scripts/contract_deployed.py`, counted by
  `CI passed`) verifies every change to `contract/`:
  - `api-openapi.json`: what the change adds must be in the OpenAPI document
    the production API publishes (`/openapi.json`), and it may not drop a
    requirement (a `required` member of a kept property, `required: true` on
    a kept parameter or request body) that production still has. Removals
    pass, and differences in wording only are notices. An addition that is
    not deployed fails until it is (re-run the check then).
  - The other files, which production does not publish: they pass only as
    the automated refresh of that file: a pull request from the bot's own
    branch in this repository, where the bot is both author and committer of
    every commit on that branch that changes the file (the sandbox events
    protocol and the relay MAC vectors have none, so every change to either
    needs the label). Re-running does not clear a hand change to them, nor a rebase
    or a merge that changes the file (a person commits it); a fresh bot run
    or the label does.

  The `contract-ahead-of-deploy` label is the exception a maintainer grants
  to the rules above, not a way around "never hand-edit": it turns the
  check's failure into a warning for SDK work prepared ahead of a rollout,
  or for a file a maintainer has confirmed by other means.
- **Vendored wire types are generated from them — never hand-edit those
  either.** `sdk-typescript/src/v2/gen/{toolbox,api}.ts`,
  `sdk-python/src/daytona/v2/_gen/{toolbox,api}/` (pydantic v2 models),
  `sdk-go/internal/gen/{toolbox,api}/` and `cli/gen/` type each wire boundary.
  After a contract refresh run `scripts/gen-contract-types.sh` (needs node,
  a JRE and Go) and let
  typecheck / mypy / `go build` surface what must adapt; CI runs it with
  `--check`.

Enums: which are open is decided once, in the contract — every string enum
in `contract/*.json` carries `x-daytona-open-enum` or `x-daytona-exact-enum`,
and every generator reads the tag. The generated wire types are OPEN where tagged (TS `(string & {})` via
`sdk-typescript/scripts/gen-contract.mjs`, which also checks its own output;
Python `UNKNOWN_DEFAULT_OPEN_API` pseudo-members carrying the wire string, and
no closed validator on an open inline enum), and every public SDK field backed by
a contract enum is CLOSED known values + `'unknown'`, normalized at the
boundary, with the raw string on a `raw<Field>` / `raw_<field>` sibling.
Vocabularies the contract does not declare as an enum (`ImageStatus`,
`MacBootMode`, …) stay open until it does, as do the three the
SDKs leave open on purpose (`LifecycleAction` on `lifecycle`, the interpreter
`language`, and the GPU type: a sandbox's `gpu_type` / `gpuType` / `GPUType`
reads the reported type as it is, a value the caller passes back to the GPU
create, whose `GpuType` / `GPUType` input is open; ADR 0001 records the
three). Python's generator turns a contract union of an open enum and any
other string (`anyOf: [{$ref: E}, {type: string}]`, or lists of them) into
its string member, bounds kept, when every enum value meets those bounds
(`sdk-python/gen/open_enum_unions.py`). It also makes the image and snapshot
`region_id` / `region_ids` optional, which the contract still requires
(`sdk-python/gen/optional_fields.py`; TypeScript `RegionsOptional` in
`gen/api-types.ts`, Go in `image_parse.go`). Known lists come from `sdk-typescript/src/v2/gen/*-enums.ts` / the
`daytona/v2/_gen` enums; never cast an open wire value into a closed public type.

TypeScript: consumers import the alias layers as namespaces (`import type *
as toolbox from './gen/toolbox-types.js'` → `toolbox.ProcessDto`;
`api.Sandbox`) — the
surface reads at every use and generated names never collide with the public
SDK types; `gen/toolbox-types.ts` / `gen/api-types.ts` are the only handwritten
files in gen dirs (null→absent transform for the toolbox surface, friendly
names for the Daytona API) — edit those, not the generated output. Python:
pydantic v2 models (`from daytona.v2._gen.toolbox import ProcessDto`;
`ProcessDto.model_validate(payload)` at the boundary, which also validates);
regeneration needs node + a JRE (openapi-generator, tooling pinned under
`sdk-python/gen/`).

## The CLI — `cli/`

Both SDKs, the CLI and the examples support volumes: the client `volumes`
service manages them, `volumes` attaches them on create, and `sandbox.volumes`
provides pull operations. The CLI exposes `volume` and `sandbox create --volume`
(also on `create-macos`). Keep these surfaces in parity across the SDKs.

The CLI's own API URL order, whatever the endpoint notes under "Version
namespaces" say about the SDKs: `--api-url`, then `DAYTONA_V2_API_URL`, then
the profile's saved URL, then `app.DefaultAPIURL` (equal to the SDKs'
`DEFAULT_V2_API_URL`). The CLI never reads `DAYTONA_API_URL` or
`DAYTONA_REGION` (regions come from `--region` only).

Like the SDKs, the CLI never follows an HTTP redirect: every HTTP client it
uses refuses them (`api.RefuseRedirect` / `api.NoRedirects`), and no 3xx body
or `Location` is read. A 3xx answer to an API, toolbox, signed-transfer or
OIDC request is `api.RedirectError` (its status as `APIError.Status`, source
`CLI`, exit 1); a redirected build-context part upload is a plain CLI error
naming the part and the status (exit 1).

The `daytona` CLI (Go) shares the SDKs' version line but is not part of the
Python↔TS parity contract. Its wire types (`cli/gen/`) are generated from
`contract/*.json` by `cli/hack/gen.sh`; its README is public-facing. Verify:
`(cd cli && go vet ./... && go test ./...)`, lint with `golangci-lint run`
(config `cli/.golangci.yml`). Release binaries: `cli/hack/build.sh` (six
targets + `SHA256SUMS`, each binary checked with `go version -m` against
`cli/go.mod`'s `go` line), consumed by `install.sh` / `install.ps1` (highest
stable 2.x by default; pre-releases only with a channel or version, except
the highest pre-release while no stable 2.x release exists) and the
Homebrew formulae of the `daytonaio/homebrew-cli` tap
(`cli/hack/homebrew/README.md`). A release's channel (npm dist-tag, GitHub
Release kind, formula) comes from its version through
`scripts/release-channel.sh`.

## Version namespaces

The Python and TypeScript packages are a thin ROOT over one namespace per API
major version; Go uses its module path's `/v2` suffix instead:

- **Root** (`sdk-python/src/daytona/__init__.py` + `_client.py`;
  `sdk-typescript/src/index.ts` + `Daytona.ts`) exports only the client
  (`Daytona`, plus Python's `AsyncDaytona`), the flat shared `DaytonaConfig`
  (no API URL, no region; `target` v0-only and deprecated — it warns,
  pointing at v0's per-call `target` / `region_id`), the SHARED error
  hierarchy (below), `DEFAULT_V2_API_URL` (`https://api.daytona.com`, production) and `V0_API_URL`. `d.v0` / `d.v2` are lazy and cached; the root has
  NO resource methods. Python's module `__getattr__` imports `daytona.v0` on
  demand (so `from daytona import v0` works) and turns names a pre-2.0 root
  exported (`from daytona import Sandbox`; the 0.x list is
  `_v0_root_names.py`, drift-checked by `test_v0_bundle.py` on a pin bump) into
  a guiding `ImportError`; any other name is a plain `AttributeError`. In TS,
  `d.v0` is the 0.x SDK's own client (see "TS `d.v0` is the real v0 client"), so
  every v0 behaviour, including unbound detached methods, is 0.x's.
- **`v2`** (`sdk-python/src/daytona/v2/`, `sdk-typescript/src/v2/`) is the SDK this
  repo writes; everything below this section describes it. Its client has NO
  API URL field either: it reads `DAYTONA_V2_API_URL` at construction, else
  `DEFAULT_V2_API_URL` (TS through a computed `globalThis.process` lookup, so
  bundlers cannot inline it — browser workers that shim `process.env` rely
  on that). There is no client-level toolbox URL
  either: every sandbox response carries its own, and only a
  per-sandbox `toolbox_url` / `toolboxUrl` override remains.
- **`v0`** (`sdk-python/src/daytona/v0/`, `sdk-typescript/src/v0/`) is the 0.x SDK
  vendored from this repository's `release/v0` line at the PINNED tag and commit in
  `scripts/v0-sdk-version` (line 1 the tag, line 2 the commit it peels to; the single
  source of truth — a moved tag fails `resolve-v0-tag.sh --verify`,
  `bundle-v0.sh` and the publish gate) by `scripts/bundle-v0.sh` at publish time —
  git-ignored, NEVER committed or hand-edited (`scripts/check-no-bundled-v0.sh`
  is an sdk-ci gate). Bumping the pin is a manual PR (docs/RELEASING.md, "The v0 pin") plus a 2.x release;
  `scripts/resolve-v0-tag.sh --verify` (sdk-ci) proves the pinned tag exists
  at the pinned commit. `scripts/v0-publish-mode.sh` (run by the publish
  gate) decides per published tree: a tree with neither the namespace
  code nor the pin (a pre-namespaces release) publishes without v0 (notice);
  namespace code without a pin, or a pin without the code, fails the gate.
  Publish builds also set `DAYTONA_REQUIRE_V0_BUNDLE=1`, which makes TS
  `build:v0` fail instead of skipping when `src/v0` is missing. Overriding the
  pin (`DAYTONA_V0_TAG`, a TAG argument, a `--src` at another commit) makes
  `bundle-v0.sh` print an UNVERIFIED-testing-output warning.
  `DAYTONA_V0_TAG` / the publish workflow's `v0_tag` input override the pin
  for testing only. Nothing is patched into v0's behavior: features such as a
  per-call v0 `target` / `region_id` (in `v0.224.0`) arrive by
  bumping the pin to a 0.x release that has them. The one exception is
  Python's object store construction: v0's `isolated_env()` cleared and
  restored all of `os.environ` with no lock, which concurrent image builds
  turned into a permanently empty environment, so `bundle_v0_python.py`
  (`_scope_object_store_env`) installs `scripts/bundle_v0_python_environment.py`
  as `_utils/environment.py` and builds the store through its
  `object_store_env()`: each `AWS_*` setting the installed obstore reads is
  replaced by an explicit argument (the build's own values, the client
  options, or the setting's default value) or cannot affect the upload
  (credential discovery with static credentials), so `os.environ` is only
  read; the few with no default to pass (`AWS_SERVER_SIDE_ENCRYPTION`,
  `AWS_CHECKSUM_ALGORITHM`, `AWS_COPY_IF_NOT_EXISTS`, settings a later
  obstore adds) are removed for the constructor alone, under one
  process-wide lock, and put back (code outside the bundle that writes those
  same variables meanwhile is not coordinated). The proxy variables stay
  visible, so the build-context upload uses the process's proxy, as v0's API
  requests (built outside `isolated_env()`) always did; only the upload's
  store, built inside it, connected directly. The step fails on a release whose
  construction no longer matches; drop it once the pinned release has the
  fix. With that pin, config
  `target` is deprecated in 2.x only (Python `DeprecationWarning`, TS
  `@deprecated` + one `process.emitWarning`, the same text); the 0.x SDK
  never deprecates it. `sdk-python/tests/test_v0_bundle.py` and
  `sdk-typescript/scripts/v0-bundle-smoke.cjs` run against the real bundle in
  sdk-ci and publish (skipped without a bundle). `d.v0` always passes `V0_API_URL`, so
  `DAYTONA_API_URL` (the 0.x SDK's variable) never reaches v0; 2.x reads it
  only for the one-time non-Cloud warning. Python: v0's dependencies are the `v0-sdk`
  extra (never plain `v0`: pip < 26 on 3.10 parses `extra == 'v0'` as a
  version and crashes every install), committed EMPTY and filled by the bundle; hatch `artifacts` keeps the
  ignored tree in wheel/sdist. TypeScript: `src/v0` compiles separately
  (`tsconfig.v0.json`, lax CJS) to `dist/cjs/v0`; the root imports it through
  the package self-reference `@daytona/sdk/v0`, which `tsconfig.json` `paths`
  map to the built declarations or, unbundled, to `src/v0-unbundled.ts`.
  v0's root manifest declares `@opentelemetry/resources` and
  `@opentelemetry/otlp-exporter-base` (`^3.1.1` / `>=0.301.2 <0.303.0` at
  `v0.244.0`, as its published package does), so the bundle takes those ranges; a runtime
  import no v0 manifest declares is pinned to the single version v0's
  `yarn.lock` resolves, so strict layouts (pnpm) resolve it; an ambiguous
  lockfile fails the bundle. The dependency
  scan also reads v0's `requireUntraced('…')` calls (with or without
  v0's lookup options), through which v0 loads the OpenTelemetry SDK at run
  time, and fails when one does not name its package as a string literal. The bundle also
  rewrites v0's `getPackageInfo()` to the bundled release, so its
  `X-Daytona-SDK-Version` / `User-Agent` report it (bundled one directory
  deeper, v0's `../../package.json` would be `dist/cjs/package.json`).
- **One error hierarchy for both namespaces.** The root defines `DaytonaError`
  plus the 12 categories v0 and v2 share (BadRequest, Authentication,
  Forbidden, NotFound, Timeout, Conflict, Gone, UnprocessableEntity,
  RateLimit, InternalServer, ServiceUnavailable, Connection), with no
  synonyms (`from daytona import DaytonaValidationError` /
  `DaytonaAuthorizationError` keep the 0.x guiding `ImportError`). Python
  (`daytona/_errors.py`): stateless marker classes that v2's classes also
  inherit in source and that v0's inherit through the bundle's anchored
  rewrite of `common/errors.py`, which FAILS if a class is missing. TypeScript
  (`src/errors.ts`): `static [Symbol.hasInstance]` consults a per-category
  registry on `globalThis[Symbol.for('@daytona/sdk/error-registry')]`, keyed
  by category name, so the ESM root and the CJS-only `./v0` copy share it; v2
  registers at module load, and the bundled v0 entry registers v0's classes
  when it loads (appended by `sdk-typescript/scripts/bundle-v0.mjs`), so v0 error
  classes imported from `@daytona/sdk/v0` are caught with no `d.v0` access.
  Version-specific errors are not
  re-exported at the root. Python's root `__getattr__` raises `ImportError`
  (not `AttributeError`) on purpose so `from daytona import X` keeps its
  guidance; the cost is that `hasattr(daytona, "Sandbox")` raises.
- **The TS registries are process-global and unversioned on purpose:** any
  `@daytona/sdk` copy loaded in the process (ESM + CJS, the bundled v0, a
  second installed copy) joins the same `instanceof` universe. That is what
  cross-copy matching needs, and the root classes are catch-alls. A future
  major that changes the error shape must change the symbol keys
  (`@daytona/sdk/error-registry`, `@daytona/sdk/v2-error-classes`).
- **v2's own error classes are dual-load safe too:** `src/v2/errors/DaytonaError.ts`
  keys every v2 error class (an explicit string table, never `class.name`) in
  `globalThis[Symbol.for('@daytona/sdk/v2-error-classes')]`, and
  `DaytonaError[Symbol.hasInstance]` matches the same-key class of another
  loaded copy (ESM + CJS in one process) after the native check; user
  subclasses keep the native check only. A jest drift test fails if an exported
  error class is not keyed. The same string tables (and `src/errors.ts`'s for
  the root classes) name each class (`nameErrorClass`), so `error.name` stays
  readable in minified bundles (`tests/error-names-minified.test.ts`, the
  tarball smoke's `error-names.mjs`); a user subclass keeps its own name.
  Published declarations name no DOM-only type (Node-only consumers compile
  them without `lib: ["dom"]`: `tests/node-only-declarations.test.ts`,
  `tsconfig.strict.node-only.json`). `exports` gives `.` and `./v2` conditional types
  (`require.types` → the CJS declarations in `dist/cjs`), checked by the
  node16 fixture `sdk-typescript/scripts/cjs-types-fixture/` in the tarball smoke.
- **Dev / non-prod endpoints (test environments only; the published READMEs mention them only as such):** v2 resolves `DAYTONA_V2_API_URL` → `DEFAULT_V2_API_URL` (the CLI's default, `app.DefaultAPIURL`, must stay equal); v0 resolves `DAYTONA_V0_API_URL` → `V0_API_URL` (passed explicitly as `api_url`/`apiUrl`). `DAYTONA_API_URL` belongs to the 0.x SDKs and CLI: 2.x reads it only to warn once per process when it names a non-Cloud URL (the SDKs ignore it). Blank = unset; no config field.
- **Ambient configuration is normalised the same way in both SDKs.**
  `DAYTONA_API_KEY`, `DAYTONA_JWT_TOKEN`, `DAYTONA_PROJECT_ID` and
  `DAYTONA_V2_API_URL` are trimmed and a blank value is unset; every
  `DAYTONA_*` variable is trimmed of one set of characters in all three SDKs,
  Python's whitespace (`str.isspace`) plus U+FEFF (Python `ambient_text`, TS
  `ambientText`, Go `ambientText`, each tested against the same list); explicit config
  values are used as given (checked against `undefined` / `None`, never
  truthiness); an explicitly empty `api_key` / `jwt_token` / `project_id`
  (`apiKey` / `jwtToken` / `projectId`) is a `BadRequestError` (400,
  `BAD_REQUEST`, source `SDK`), like every invalid-configuration error,
  including TS's refused `apiUrl` / `serverUrl` / `toolboxUrl` keys. The
  API key or JWT is the one explicit value that is trimmed: surrounding HTTP
  whitespace (space, tab, CR, LF) is removed, as the TypeScript and Go HTTP
  stacks did on the wire before the SDK checked it (Python's refused a padded
  value; ambient ones are trimmed as above). An empty explicit credential is
  the non-empty-string error above (checked before trimming); a
  whitespace-only one is `must not be blank`; a trimmed one that is not
  printable ASCII fails the header rule (`header_text` / `headerText`, Go
  `headerText`: `must be printable ASCII`, or for an untrimmed header value
  such as an idempotency key `must have no leading or trailing whitespace`).
  Each is that error, naming the field, option or variable, never the value.
  An explicit credential of either kind leaves both ambient credentials
  unread.
  Python redacts a header the HTTP client refuses from every error text it
  raises or chains (`_transport_errors.py`, spans included) and refuses a
  non-ASCII bearer before encoding it (`bearer`). In TypeScript, credentials and the fields
  holding them on the root and v2 clients, handles, transports and auth
  providers are non-enumerable (`concealFields` in `src/diagnostics.ts`), and
  SDK-built axios instances add the bearer per request (unless the request
  names `Authorization`, `null` included) instead of keeping it in
  `defaults.headers`; a test walks every enumerable property of those objects
  for a credential. `d.v0` is the bundled 0.x client, which keeps its own
  credential handling and storage. Missing
  credentials are `AuthenticationError` (401, `UNAUTHORIZED`, `SDK`). The
  TS root validates the copy it keeps: every enumerable key (own or
  inherited) must be known, each known key and the nested `events` are read
  once. The deprecated root `target` stays, deprecated, for all of 2.x.
- **TS `d.v0` is the real v0 client, loaded synchronously.** The getter
  builds the 0.x SDK's `Daytona` on first access through the package-internal
  `#v0-loader` import (package.json `"imports"`): `loaders/v0-node.cjs`
  (a literal `require('../dist/cjs/v0/index.js')`) for the ESM build,
  `loaders/cjs/v0-node.cjs` (a literal `require('../v0/index.js')`) copied
  into `dist/cjs/loaders/` and mapped by
  `dist/cjs/package.json` (written by `scripts/write-cjs-package.mjs`; Node
  rejects `..` in an imports target, so the CJS scope carries its own) for the
  CJS build. Both are literal relative requires of the file `exports["./v0"]`
  points at, so esbuild (and plain Node) inline v0: a bundled Node app needs
  no `node_modules`, and a static `@daytona/sdk/v0` import (types, errors)
  shares the same module (`instanceof` holds). webpack resolves a `webpack` condition to
  `loaders/v0-node-webpack.cjs`, which requires `@daytona/sdk/v0` from
  `node_modules` at run time (`__non_webpack_require__`): inlining v0's
  dependency graph trips a webpack bug in braces / picomatch and fails every
  production build. sdk-ci's tarball smoke runs both shapes. A `browser`
  condition maps to `loaders/v0-browser.mjs` / `loaders/cjs/v0-browser.cjs`,
  which import the ESM v0 build (`dist/esm/v0`) statically, so `d.v0` works
  in browsers and stays synchronous; a browser bundle evaluates v0 when the
  root loads. In Node nothing
  loads v0 at root import (the tarball smoke checks v2-only use in a fresh
  process). A failed load is not cached; `close()` disposes the cached v0.
- **Browser apps:** a browser bundle of the root carries v0 (about 850 kB
  minified with webpack; `@daytona/sdk/v2` alone is about 64 kB and carries
  none). `./v0` has a `browser` condition pointing at an ESM build of the
  bundle (`dist/esm/v0`, built by `scripts/build-v0.mjs` with the 0.x SDK's
  `__esmRequire` shim over every `require(`, so bundlers do not try to pull
  v0's lazily required Node modules, with v0's statically importing Node
  loaders (`utils/NodeLoaders`) replaced by the empty stub that v0's own ESM
  build serves to non-node conditions, and with every relative import fully
  specified, which webpack's strict ES module resolution needs) and
  package.json carries v0's own `browser` stub map (`bundle-v0.mjs` fails if
  it drifts from the pinned release's). `bundle-v0.mjs` also defers the one
  `Buffer` v0 builds at module load, so the root loads in a browser with no
  polyfills; sdk-ci builds it with esbuild and webpack `--target web` and runs
  it with `Buffer` / `process` / `require` shadowed. v0 operations that use
  Node APIs still need the 0.x SDK's polyfills. Every browser client comes
  from the root. A browser app that needs no v0 can alias the root's
  `#v0-loader` to a stub in its bundler config, so it carries no v0.
- **The v0 client is reachable only through the root.** The bundle
  steps hide v0's client classes: Python `Daytona` / `AsyncDaytona` /
  `DaytonaConfig` resolve only as `_Daytona` / `_AsyncDaytona` /
  `_DaytonaConfig` (the public names raise an `ImportError` naming
  `Daytona().v0`; the list is `HIDDEN_CLIENTS` in `v2/_exports.py`), and TS
  `Daytona` / `DaytonaConfig` are re-exported as `RootOnlyClientV0` /
  `RootOnlyConfigV0` (names unlike the public ones, so no compiler suggests
  them for a failed import; a CJS `require('@daytona/sdk/v0').Daytona` throws the same
  guidance when called, through a non-enumerable stub `build-v0.mjs` appends;
  a stub, not a throwing getter, so `jest.mock` automocking still works). The root's
  `.v0` reads the private names; `DaytonaV0Client` (TS root) types a stored
  client. Both roots' URL-field errors say "SDK 2.x targets Daytona Cloud. For
  a custom API URL, stay on SDK 0.x."
- **The v2 client is reachable only through the root too.** Python
  `daytona.v2` does not bind `Daytona` / `AsyncDaytona` / `DaytonaConfig` (or
  their `…V2` aliases); the root imports them from `v2._sync` / `v2.daytona` /
  `v2.types`, and a runtime-only `daytona.v2.__getattr__` raises `ImportError`
  naming `Daytona().v2`. TS `src/v2/index.ts` exports neither `Daytona`,
  `DaytonaV2` nor the `DaytonaConfig` type; `scripts/write-cjs-package.mjs`
  appends non-enumerable throwing stubs for `Daytona` / `DaytonaV2` to the
  CJS v2 entry, and the root exports `DaytonaV2Client`. The Python root's
  `DaytonaV2Client` / `AsyncDaytonaV2Client` / `DaytonaV0Client` /
  `AsyncDaytonaV0Client` are annotation-only: under `TYPE_CHECKING` they alias
  the real classes, at runtime they are `_AnnotationOnly` stand-ins
  (`_client.py`) whose call and subclassing raise `TypeError` and whose `isinstance` checks
  delegate to the real class (they are not mock specs). The root's `.v2` /
  `.v0` must build through the private names (`_DaytonaV2`, `_load_v0`), never
  through these. Internal tests that
  drive the v2 client import it from its module (`v2/Daytona.ts`,
  `daytona.v2._sync`), never from the namespace.
- **Unbundled TS installs** (source checkouts, git installs, `npm pack` without
  `scripts/bundle-v0.sh`) get a stub as `./v0`: `scripts/build-v0.mjs` compiles
  `src/v0-unbundled.ts` into `dist/{cjs,esm}/v0` whenever `src/v0` is absent,
  so `exports["./v0"]` resolves and strict root-only consumers type-check. The
  stub exports `__daytonaV0Unbundled`, so the root's `d.v0` throws the 501
  `NotSupportedError` ("not included in this build") on first access; its
  `RootOnlyClientV0` throws a plain `Error` with the same text if constructed.
  Published packages always carry the
  bundle (the publish job checks it).
- Value exports (classes, enums) shared by both namespaces carry suffixed
  aliases (`SandboxV0` / `SandboxV2`); type-only names do not. The v2 lists
  are committed (`v2/_exports.py` `SHARED_WITH_V0`, `src/v2/index.ts`), the v0
  ones are appended by the bundle, and both bundlers fail when the committed
  v2 list and the pinned v0 release's shared set disagree. The hidden client
  classes get no suffixed alias in either namespace.

## Where to look

Paths below are inside the v2 namespace.

| Concern | Python (`sdk-python/src/daytona/v2/`) | TypeScript (`sdk-typescript/src/v2/`) |
|---------|---------------------------|-------------------------------|
| Public exports | `__init__.py`, `_exports.py` | `index.ts` |
| v2 client / sandbox handle (async-native `AsyncDaytona` / `AsyncSandbox`) | `daytona.py`, `sandbox.py` | `Daytona.ts`, `Sandbox.ts` |
| Synchronous surface (`Daytona`, `Sandbox`, …) — GENERATED | `_sync/` package (one file per async module; `_sync/_runtime.py` is the hand-written glue) ← `sdk-python/gen/gen_sync.py`; bridge in `_bridge.py` | *(n/a — TS is async-only)* |
| Sans-I/O request/parse layer | `_core.py` | (inline per namespace + `http.ts`) |
| Transports (sync + async / axios + fetch-SSE) | `_transport.py`, `http.py` | `http.ts` |
| Process engine namespace | `process.py` | `Process.ts` |
| Interpreter (kernel-backed code) | `interpreter.py` | `Interpreter.ts` |
| fs / git | `filesystem.py`, `git.py` | `FileSystem.ts`, `Git.ts` |
| Platform services | `services.py`, `snapshot.py`, `secret.py`, `registry.py` | `Images.ts`, `Snapshots.ts`, `Volume.ts`, `Secret.ts`, `Registries.ts` |
| Volume models / sandbox volume operations | `volume.py`, `sandbox_volumes.py` | `Volume.ts`, `SandboxVolumes.ts` |
| Errors + code catalog | `errors.py`, `_codes.py` (public view `codes.py`) | `errors/DaytonaError.ts`, `codes.ts` |

## The migration tool — `upgrade/`

`daytona-upgrade` moves 0.x code onto SDK 2.x: an npm package in
`upgrade/typescript/` (`npx @daytona/upgrade`, ts-morph) and a PyPI package in
`upgrade/python/` (`uvx daytona-upgrade`, LibCST). Same flags, exit codes,
comment format and JSON report (`upgrade/mapping/report.schema.json`) in both:
a behavior change lands in both packages in the same PR, like the SDK parity
contract (deliberate exceptions: `.gitignore` handling, generated-file
skipping and Vue / Svelte / Astro component script blocks exist only in the
TypeScript tool).

- **One table.** Both read `upgrade/mapping/mapping.json` (what stays at the
  root, the moved client members, the 0.x config fields, and one v0 → v2
  suggestion per public 0.x method). Edit it there, then run
  `node upgrade/scripts/sync-mapping.mjs` (copies it into both packages,
  drift-tested in each suite) and `node upgrade/scripts/gen-guide.mjs`
  (renders `upgrade/MIGRATION.md`); never hand-edit the copies or the guide.
- **Coverage checks.** `node upgrade/scripts/check-v0-surface.mjs --src <0.x
  checkout>` fails when a public 0.x method at the pinned tag has no entry, so
  a pin bump that adds 0.x surface needs mapping rows.
  `node upgrade/scripts/check-v2-surface.mjs` checks every v2 suggestion's call
  and argument names against the SDK sources in this repository.
- **Direct rows.** Mark a row `direct` only when the v2 call has the same
  effect, arguments and result as the 0.x call (nothing for a note to say) and
  is mechanically writable from it; any difference is `differs`. A direct row
  carries `rewrite`: the `v2Receivers` entry the call is made on and a
  per-language template over `{receiver}` and the call's positional arguments
  `{0}`, `{1}`, ... (each once, in order); a call passing an argument by
  keyword is not covered by it. The schema requires `rewrite`
  exactly on direct rows; `check-v2-surface.mjs` binds each template to the
  `v2Receivers` classes (which must not have a member of the 0.x name) and
  to the method the row's `v2` form calls, and each of those classes to the
  SDK's v2 exports. Today only
  `ptyHandle.sendInput` is direct.
- **Shared GPU cases.** `upgrade/mapping/gpu-parity-cases.json` holds 0.x
  GPU statements in both languages and what both tools report for them;
  both suites run every case. A change to the GPU suggestions adds or
  updates a case there.
- **The `--json` report is public.** `upgrade/mapping/report.schema.json`
  stays open so reports from later 2.x releases still validate: no
  `additionalProperties: false`, and each vocabulary lists its values under
  `examples`. Both suites validate the tools' output against a strict copy
  derived from it (`tightened` in `upgrade/typescript/tests/report.test.ts`,
  `upgrade/python/tests/report_schema.py`), so a new field or value must be
  added to the schema in the same PR. Renaming or removing a field or value
  needs a major version ([VERSIONING.md](docs/VERSIONING.md), "The migration tool").
- **Runtime guard.** The moved client members are also the root clients'
  runtime guard (`_MOVED_TO_V0` in `sdk-python/src/daytona/_client.py`,
  `MOVED_TO_V0` in `sdk-typescript/src/Daytona.ts`); a test in each SDK pins them
  to the mapping.
- The tools never rewrite v0 code to v2: `--suggest-v2` only writes
  `daytona-v2:` comments. `docs.base` in the mapping is the generated guide
  on GitHub (`upgrade/MIGRATION.md` on `main`) until the Daytona docs publish
  it (docs/RELEASING.md, "The migration guide"); every suggestion links
  `docs.base#<anchor>`, and `upgrade/scripts/docs-links.test.mjs` checks each
  anchor exists in the guide. `sdk_publish.yaml` refuses to publish the tool
  while `docs.placeholder` is true.
- **Lockstep versions.** `sdk_publish.yaml` publishes the tool with the SDKs at
  the same version (`publish_upgrade`), and the tool targets that SDK
  release (`sdk-target.ts` / `sdk_target.py`: a pre-release pins it, a stable
  `X.Y.Z` writes `^X.Y.Z` / `>=X.Y.Z,<X+1`; the placeholder `0.0.0` keeps the
  mapping's `range` / `specifier`). The SDKs' moved-member guidance names the
  tool release of their own version. A publish run only builds and packs
  the tool (`build-upgrade`); each tool package uploads once its SDK version
  is visible on that registry.
- **The project's 0.x version** (`v0-version.ts` / `v0_version.py`): read from
  the closest lockfile, else the manifest's lower bound, and compared with the
  mapping's `v0Version` (the pin; `check-v0-surface.mjs` keeps them equal and
  `--write-v0-exports` updates it). Older and newer-patch versions warn
  (`warnings` in the report, never a manual item), a newer minor refuses
  (`newer-v0`, exit 2) unless `--allow-newer-v0`. Messages are identical in
  both tools (`upgrade/mapping/v0-version-messages.json` holds shared
  expectations both suites assert). A pin bump is a manual PR
  (docs/RELEASING.md, "The v0 pin").
- **Verify:** `scripts/test-upgrade.sh`, and for the pinned 0.x examples end to
  end `bash upgrade/scripts/check-examples.sh --src <0.x checkout> --py-wheel
  <built 2.x wheel> --ts-tarball <packed 2.x tarball>`
  (`.github/workflows/upgrade-tool-ci.yaml` shows how CI builds them).

## Load-bearing conventions

- **Code executions never send `timeoutMs`.** The toolbox API rejects it
  (`UNSUPPORTED_OPERATION`). The SDKs
  implement interpreter `timeout` CLIENT-side — wait to the deadline, then
  interrupt the kernel (INT, ^C semantics) and return the interrupted result
  (`wait_or_interrupt` / `waitOrInterrupt`).
- **Every duration is in seconds** (the rule; the TypeScript exceptions are listed below). Python keeps bare names (`timeout`,
  `execution_timeout`, `request_timeout`, `escalate_after`,
  `reconcile_interval`, `idle_close`, ...); API-stored durations keep their
  `_seconds` names. TypeScript names end in `Seconds` (`timeoutSeconds`,
  `executionTimeoutSeconds`, `requestTimeoutSeconds`,
  `reconcileIntervalSeconds`, `idleCloseSeconds`, `escalateAfterSeconds`,
  ...). Fractions are allowed unless the wire needs whole seconds (then they
  are validated). The wire keeps its own units (`timeoutMs` for toolbox
  process execs/waits). Timestamps are not durations: the toolbox's Unix
  millisecond timestamps are named `timestamp_ms` / `timestampMs` (log frames,
  filesystem events). The toolbox namespaces follow the rule: a positive
  value is sent as at least 1 ms (TypeScript `exactMs` in `ProcessWire.ts`,
  Python `timeout_millis_from_seconds`), and a caller budget or deadline
  above the longest timer is no limit (TypeScript `secondsToMs` /
  `aboveTimerMaximum`, Python `wait_budget` / `above_timer_maximum`). The
  client, lifecycle and platform-service options (images, snapshots,
  volumes, build logs, docker) are in seconds too; no option takes
  milliseconds.
- **The request timeout is a total-time bound, the same in both SDKs.**
  Configured once on the root client (`DaytonaConfig.request_timeout` /
  `new Daytona({ requestTimeoutSeconds })`), default 60 s; `0`, or a value
  above 2,147,483.647 s (the longest JavaScript timer), means no limit (the
  events hub's durations clamp to that maximum instead). It bounds
  one ordinary call from sending it to reading the last byte of the response,
  with ONE deadline for the whole call: resolving the bearer (a token
  exchange or sandbox-token mint), the request, a 401 refresh and its retry
  share it (Python `_request_deadline` around the transport call, TS an
  abort-signal timer armed in the axios interceptor whose `deadlineAt` survives
  the retry; httpx's and axios' own timeouts are per phase or idle timers, not
  this). Every timer the SDK arms for it treats a delay above
  `MAX_TIMER_DELAY_MS` as no bound (`boundedTimerDelay`). Not cut by it: waits, long polls and holds
  (they pass their own `timeout`, or `0`; Python `/wait` paths and
  `unbounded_read`), streams (bounded only until their response headers
  arrive), and file transfers (Python `RequestSpec(transfer=True)` /
  `transport.request(..., transfer=True)`, TS `transferRequest(...)` on axios
  or `fetch(..., { transfer: true })`). A new call of one of those kinds must
  opt out the same way in both SDKs. File transfers are exempt from the total
  deadline but idle-bounded: one fails with `ClientTimeoutError` once no
  bytes move for the request timeout (connecting, the request body, the
  response headers, every body gap; `0` = no idle bound), and one that keeps
  moving bytes is never cut. Python gives a transfer httpx's per-phase timeout
  of that length (`_client_timeout`); TypeScript arms an idle watchdog
  (`IdleWatchdog`), kicked by upload progress where the runtime reports it
  (Node's http adapter, a streamed `fetch` body) and by every response chunk;
  where it cannot see upload progress (the fetch adapter, a request body over
  64 KiB) the bound starts at the response headers. Build-context part
  uploads (straight to storage, outside the transports) follow the same
  rule: an attempt fails once no bytes move for the request timeout, is
  retried, and the last stalled attempt is `ClientTimeoutError`; each part
  is sent in 64 KiB pieces (Python httpx per-phase timeouts in
  `_context_upload.py`, TypeScript an `IdleWatchdog` over a streamed body in
  `contextUpload.ts`); the one exception is a TypeScript in-memory part in a
  browser, Bun or Deno, which is sent whole and has no idle bound (Python
  pieces every part, and also bounds reading the archive: its file reads run
  in worker threads abandoned on cancellation). The CLI bounds a
  part the same way, at 60 s.
  **Every response body the SDK buffers whole is capped**, through both
  transports in both SDKs (JSON, the in-memory reads, multipart bulk reads,
  error bodies): `max_response_bytes` / `maxResponseBytes` on the client
  config (an integer up to 2^53 − 1; Python `None` / TypeScript `undefined`
  or `null` keep the 1 GiB default, `0` means no limit, any other value is a
  `BadRequestError`) and per call on the in-memory reads (the same values;
  unset keeps the client's cap): `read_bytes` / `readBytes`, `read_text` /
  `readText`, `read_many` / `readMany` (the whole multipart body), the
  recording download. A declared `Content-Length` over the cap is refused
  before the body is read, otherwise reading stops once it passes, and the
  connection is closed (Python `_body_limit`, TS `boundedAdapter.ts` /
  `readFetchText`). A compressed body is capped on its decoded bytes:
  Python reads the wire bytes and decodes gzip (also sent as `x-gzip`) /
  deflate itself in steps of at most 64 KiB (`DECODE_STEP`), so at most one
  step past the cap is ever produced, asks only for those
  (`Accept-Encoding: gzip, deflate`), refuses any other encoding undecoded, and refuses compressed data that stops before
  its end as a `ConnectionError`, like a body cut short on the wire; in
  TypeScript the runtime decodes the body, and every decoded chunk is checked
  against the cap before it is kept (on Node both adapters decode in chunks
  of at most 16 KiB, measured by `tests/transfer-bounds.test.ts`; other
  runtimes use their own chunk sizes). A refused success response is `PayloadTooLargeError`
  (413, `PAYLOAD_TOO_LARGE`, `SDK`); an error response keeps its status's
  error. TypeScript sends every axios request through `boundedAdapter`:
  Node's http adapter where the runtime has it, else its own `fetchAdapter`
  (never axios' xhr or fetch adapters, which buffer before checking in some
  runtimes); the runtime suite's `capOk` check holds every runtime to it.
  Streamed bodies (`download_file` / `downloadFile`, log, event and
  build-log streams, watches) are never buffered whole, so their total size is
  never capped; each event of an SSE stream (process logs, watches) is
  bounded, though (see "Watches are callback-only" below). For large files, or content
  from a sandbox you don't trust, use `download_file` / `downloadFile`, which
  stream to disk with progress and cancellation. TypeScript's `downloadFile`
  is Node.js-only (a browser build throws `NotSupportedError`); in a
  browser, the in-memory reads (under their cap) and a pre-signed download
  URL (`presignedDownloadUrl`), which the browser fetches directly, are the
  options.
  A per-call timeout (a wait's budget plus its slack, for a process wait
  its round's hold plus the slack, the `run()` / `session.run()` create
  hold included; a sandbox create POST that asks the server to hold,
  bounded by max(request timeout, hold + 5 s) so a healthy hold is never
  cut, with no bound when the request timeout is `0` or the hold is above
  the timer maximum, while a create with no hold stays
  an ordinary request; a git remote call, `fs.move()`'s `timeout` /
  `timeoutSeconds` (Go `MoveOptions.Timeout`, where zero keeps the request
  timeout and `NoTimeout` is no limit), the
  Docker status poll, the events ticket mint; Python `RequestSpec(timeout=…)`
  / `transport.request(..., timeout=seconds)`, TS `config.timeout` / `fetch`'s
  `timeout`) replaces the request timeout for that call with the same
  meaning: one deadline from before credential resolution (the bearer
  exchange or mint, the request, a 401 refresh and its retry) to the last
  byte, `0` or a value above the timer maximum meaning no limit (Python
  `_total_seconds`, TS `armRequestDeadline`). The project-token exchange
  request is itself also bounded by the client's request timeout (it is
  shared by concurrent calls), so a per-call timeout longer than the request
  timeout does not lengthen it. On a stream the per-call timeout likewise
  bounds opening it, until its response headers (Python
  `_stream_open_seconds`, on `open_stream` and `open_exclusive_stream`);
  the transport bounds no stream's body as a total, by either timeout. One
  transport exception: Python's `open_exclusive_stream` keeps an explicit
  finite per-call `timeout` as httpx's idle-read bound on the body unless the
  spec sets `unbounded_read` (the build-log follower does); with no per-call
  `timeout` it clears the read bound, so the request timeout bounds no gap
  after the headers. Callers may bound a body themselves: Python's build-log
  discovery (`_discover`) and one-shot read (`read_build_logs`) wrap their
  body read in `anyio.move_on_after` with a deadline from their timeout. A
  transfer's own timeout replaces the request timeout as its idle bound
  (Python `_transfer_idle_seconds`, TS `transferRequest` / `fetch`'s
  `timeout`), never as a total deadline; resolving a transfer's credential
  (the bearer, a 401 refresh) is bounded by that idle bound too.
- **TypeScript rejects unknown option keys at runtime.** A covered options object
  declares its known keys once, with
  `optionKeys<T>()({ ... })` from `src/v2/options.ts` (a compile error when the
  list misses a key of `T` or names one `T` lacks), and its entry point calls
  `assertKnownOptions('TypeName', options, KEYS)` (or `snapshotOptions`, which
  also copies it), which throws `BadRequestError` (400, `BAD_REQUEST`, source
  `SDK`) naming the key; inherited enumerable keys count (symbol keys too), and a value that is
  not an options object (`null`, a boolean, an array: an older positional
  argument; a built-in such as a `Date` or a `Map`) is refused (the root
  constructor alone reads `null` as no configuration, as Python does `None`). A key in
  `RENAMED_OPTIONS` (`timeout`, `executionTimeout`, `escalateAfter`,
  `requestTimeout`, the 0.x `requestTimeoutMs`, `delay`, `reconcileIntervalMs`,
  `idleCloseMs`) whose replacement is
  a known key gets a message naming both, for `timeout`: "`timeout` was
  renamed to `timeoutSeconds` (seconds)".
  Pass-through maps inside options (`env`, `labels`, ...) are never checked.
  Python needs no helper: unknown keywords already raise `TypeError`. Applied
  to the client configuration (`DaytonaConfig`, `SandboxEventsConfig`), to
  every client, sandbox-lifecycle and platform-service options object
  (nested `resources`, ports and volume mounts included, and the
  `IfMatchOptions` of the network-policy and secrets updates) and to every
  toolbox options object (process, session, PTY, interpreter, filesystem,
  git, computer use, including nested `TerminalSize` /
  `ComputerUseRegion` and the `{ cmd }` / `{ argv }` command).
- **TypeScript `null` in options, as it stands.** Over every option of the
  client, the `Sandbox` handle's lifecycle and platform calls and the
  platform services (toolbox namespaces aside), TypeScript reads `null`
  exactly as Python reads `None` except where noted:
  - omitted in both: every create, `createFromBuild()` and fork option
    `None` omits (nested fields included; the network policy is an explicit
    null in both), every list, `iter()` and search option except
    `images.list()` / `iter()`'s `anonymous`, `get()`'s `toolboxUrl` /
    `accessToken`, `findByName()`'s `region`, `getLimits()`'s
    `organizationId`, `captureImage()`'s `name` / `idleExpirySeconds`, each
    `updateLifecyclePolicy()` field, the image options of `images.build()` /
    `pull()` (`name`, `idleExpirySeconds`, `builderSandbox` and its `region`,
    the deprecated `region`, `cpuArch`),
    `secrets.set()`'s `description`, `volumes.create()`'s `bucket` and each
    optional field of it, `registries.set()`'s `password` /
    `description`, the reservations' `idempotencyKey`
    (create, `createBulk()`, `renew()`) and `macModels.catalog()`'s `region`;
  - refused in both (`BadRequestError` before any request): every lifecycle
    and Docker wait budget (`start`, `stop`, `pause`, `resume`, `delete` by
    handle and by id, `wait()`, `docker.waitUntilReady()`), the create and
    fork `waitSeconds`, `createGpu()`'s `gpuCount`, `wait()`'s `until`, `ifMatch`, `followBuildLogs()`'s
    `onLogs`, `images.pull()`'s `wait`, `images.list()` / `iter()`'s
    `anonymous`, `volumes.get()`'s `create` / `idOnly`, `volumes.create()`'s
    `name` and `bucket.name`, `volumes.delete()`'s `idOnly`, `secrets.set()`'s
    `allowedDomains` / `ifNotExists`, `registries.set()`'s `username` / `kind`, the
    reservations' `region`,
    `createBulk()`'s `count`,
    `ports.expose()`'s `public` and `sandbox.volumes.pull()`'s `requestId`;
  - the client configuration (root and v2 `DaytonaConfig`, nested
    `SandboxEventsConfig` included): `null` is unset for every optional
    field, as Python's `None` (`apiKey: null` leaves `DAYTONA_API_KEY` to
    apply; `reconcileIntervalSeconds: null` disables the timer, as
    `reconcile_interval=None` does), except two fields where TypeScript's
    `null` keeps the default and Python's `None` reads as false:
    `sharedHub` (Python `shared_hub=None` gives a private hub) and
    `events.enabled` (Python `enabled=None` turns events off);
  - TypeScript-only: `autoDelete` (create, `get()`, fork) refuses `null`;
    `followBuildLogs()`'s `signal` omits it;
  - TypeScript refuses `null` where Python's `None` omits, for now
    (accepting it later is additive): `images.get()` / `snapshots.get()`
    `wait` and `timeoutSeconds`, `images.pull()` and
    `images.buildFromContext()` `timeoutSeconds`,
    `volumes.create()` `sizeGib` and `type`, `ports.signedPreviewLink()`
    `expiresInSeconds`, `createAccessToken()` `ttlSeconds` / `operations` /
    `ports`, `followBuildLogs()` (client and sandbox) `cursor` /
    `timeoutSeconds` / `onEvent`; `reservations.create()` and `createBulk()`
    `model`, `autoRenew`, `autoRenewWhenEmpty`, `periods`, and `termDays`;
    `createBulk()` `minCount`; `reservations.renew()` `periods`; `reservations.update()`
    `autoRenew` and `autoRenewWhenEmpty`; `sandbox.volumes.pull()`
    `timeoutSeconds`; and `sandbox.mcp.endpoint()`
    `ttlSeconds`.
- **Errors have one shape.** v2 category names are identical in both SDKs
  (`AuthenticationError` 401, `ForbiddenError` 403, `ClientTimeoutError` for
  the client's own timeout, ...); no `Daytona…` synonyms in v2. Errors carry
  `.code` only (no `error_code` / `errorCode`); `code` and `source` are open
  vocabularies (an unknown code is kept verbatim, the class falls back to the
  HTTP status). An error response's body is read for a code, source and
  details only when its media type is exactly `application/json`
  (case-insensitive, parameters ignored: Python `is_json_media_type`, TS
  `isJsonMediaType`), on every error path (the transports, the byte reads,
  the bulk read, build logs, the token exchange); any other body is only the
  message of the status's own error. Constructors take the message plus options: TS
  `new XError(message, options?: ErrorOptions)`, Python
  `XError(message, *, status_code=None, code=None, source=None, ...)`, with the
  same defaults (`TransferCancelledError()` → "file transfer cancelled", 499,
  `REQUEST_CANCELLED`, `SDK`; `ClientTimeoutError` → 408, `REQUEST_TIMEOUT`,
  `SDK` on every transport path, message "operation timed out" by default; a
  field passed as `None` / `undefined` takes its default; `ConnectionError`
  → source `SDK`). Errors the SDK raises itself carry `source='SDK'`, and the
  catalog's status, code and class where the catalog has one (an invalid
  argument is `BadRequestError` 400 `BAD_REQUEST`; build them with
  `create_error` / `badRequest(message)` / `createDaytonaError(message,
  status, code, 'SDK')`, never `new DaytonaError(...)`, which a TS guard test,
  `tests/sdk-raised-errors.test.ts`, holds to a shrinking list); local
  I/O and protocol failures carry the source only. A response that breaks the
  contract in a field the SDK reads or returns is `BadRequestError` 400
  `BAD_REQUEST` `SDK` naming the field, with no exception: every response
  the client, lifecycle, platform services and toolbox map is checked
  against the contract fields it reads, nested fields and list items
  included (TS `checkResponse` in `src/v2/responseFields.ts` and the toolbox
  mappers, Python the generated models through `expect_*` and the typed
  toolbox models), and an id another request follows is checked before
  that request; fields it neither reads nor returns, such as a pre-signed
  URL response's `url`, are not checked. A discriminator value or stream
  event this release does not know is NOT a contract break (a later 2.x API
  may add one, VERSIONING.md's one-minor-ahead promise): an image source of
  another kind is Python `UnknownImageSource(raw_type=…)` / TS
  `{ type: 'unknown', rawType }`, and a build-log event of an unknown name is
  skipped unparsed without moving the cursor, as watches skip theirs; a known
  discriminator keeps every check, and a type that is not a non-empty string
  is still malformed. The SDKs never follow an HTTP redirect: a 3xx response
  is a `DaytonaError` carrying its status, source `SDK` (in a browser, fetch's
  opaque redirect reads status 0 and gives the same error with no status;
  Python
  `redirect_error`, TS `redirectError`; axios `maxRedirects: 0`, fetch
  `redirect: 'manual'`, httpx's default), and the events WebSocket refuses a
  3xx handshake (Python `process_redirect`, TS `ws` / WHATWG defaults). Integers match between the SDKs except
  in one case: a JSON number written with a zero fraction (`3.0`) is not an
  integer in Python, which refuses it, while TypeScript's `JSON.parse` cannot
  tell it from `3`, so only Python can refuse it. An id or name a call puts
  into a request path is a non-blank string with no surrogate code point
  (in TypeScript an unpaired UTF-16 surrogate) that is not `.` or `..`
  (Python `path_segment`, TypeScript `pathSegment`). Python callers should not star-import
  `daytona.v2` errors: `ConnectionError` / `FileNotFoundError` shadow the
  built-ins.
- **Generated wire types must not reach the public surface** (the rule; the
  remaining exceptions are the guards' `ALLOWED` lists). No public export,
  and no type in a public signature, comes from `daytona.v2._gen` /
  `src/v2/gen` (alias layers included). Inherited members, index signatures
  and base types count. `tests/test_public_surface_generated.py`
  and `tests/public-surface-generated.test.ts` walk everything reachable from
  the entry points and fail on a new violation or a stale entry in their
  `ALLOWED` lists, which only shrink.
- **Sandbox fs paths are absolute.** Every remote path of `sandbox.fs` must
  start with `/` and is refused locally otherwise (Python `sandbox_path`, TS
  `sandboxPath`); git pathspecs stay relative to the repository. A path list is
  a real sequence / array of strings, never a bare string, and bytes are any
  bytes-like value (Python buffer, TS `ArrayBuffer` or view), sent exactly.
- **A closed v2 client raises `ClientClosedError`** (`CLIENT_CLOSED`, source
  `SDK`, no HTTP status) for every new request through it or its handles, in
  Python sync, async and TypeScript; `root.v2` after `root.close()` builds a
  fresh client. A shared events hub is not closed by one of its clients.
- **Process waits hold at most 30 s per request** (the server hold; reads
  are bounded at the round's hold plus 5 s, at most 35 s). Go runs with
  `Stdout` / `Stderr` writers are the exception: they follow one log stream
  for the whole run, resumed from its last cursor when it goes idle or drops
  (a failed, reset or cut connection, the client's own timeout, a 429 other
  than `LIMIT_EXCEEDED`, a 5xx other than 501; at most three drops in a row
  without a new event; `RunCode` resumes only a dropped stream), as the CLI's `sandbox exec` / `session run` do. The create hold of
  `run()` / `session.run()` (`waitMs`) and every `/wait` round (`timeoutMs`)
  are capped at one round (Python `PROCESS_WAIT_ROUND_SECONDS`, TS
  `PROCESS_WAIT_ROUND_MS`, Go `processWaitRound`), each read bounded by its
  hold plus the wait slack; a longer or unlimited caller budget is waited out
  in rounds, and a dropped round is retried within the wait's transport retry
  limit. The process-record read after a `timed_out` round is bounded the same
  way (one round plus slack, never the whole budget or the client's request
  timeout) and also follows the round that spends the budget and a round
  answered after the budget ran out, so a process that ended with that round
  is reported. It is skipped after any other round that answers a bare
  `timed_out` (no exit code, no signal) when a record of the process (its
  create response, the handle's `get()` / `Get`, or an earlier record read)
  showed no execution timeout: then `timed_out` can only be the expired hold;
  a record the SDK could not parse shows nothing. The create request is never
  retried.
- **Log reads after a process ended are bounded.** The page walks that
  collect a finished process's log (Python `_all_log_pages`, TS
  `collectLogPages`, Go `collectLogPagesHead` / `collectLogs`, whose inline
  create page counts, the CLI's `finishProcessLogs`) and the PTY tails
  (Python `_read_tail_page`, TS `terminalConnection`, Go `readTailPage`, each
  after its first page) end at a next cursor they already read from, and stop
  at 4,096 pages or 256 MiB of frame data (UTF-8 for text, decoded bytes for
  base64; the page that crosses it is not kept or written) with
  `PayloadTooLargeError` / `ErrPayloadTooLarge` (413, `PAYLOAD_TOO_LARGE`,
  `SDK`; the CLI exit 1, `*ProcessLogTooLongError`, with a hint naming the
  cursor to resume from). Python and TypeScript return no output with the
  error; Go returns the frames read before the page that crossed the ceiling
  with `Reason` unknown, so the partial output is never reported as a
  complete run. A timed-out run's snapshot keeps its eight-page limit. Go's
  streaming runs (`followResuming`, with writers or callbacks) are bounded
  once the process is known to have ended (a terminal create, a stream state
  event, or `RunCode`'s wait): the follow, resumes included, gets
  `followAfterEndGrace` (10 s) to reach eof, then the request in progress is
  cancelled and the rest is read by pages from the last cursor with the same
  ceiling; events after the end count toward 4,096,000 events and 256 MiB of
  frame data. A Go stream that never reports the end (`Exec` with writers
  runs no concurrent wait) is a running process and stays bounded only by the
  run's `Timeout`.
  The CLI's follow (`followResuming`) uses the same grace and paged hand-off
  after the create or a stream state event reports the end, without Go's
  event and byte count during the grace, and does not resume a drop after the
  end at all. In both, only the grace's own cancellation (or a drop) hands
  over to the pages: an error of the caller's writer or callback that lands
  at the same moment is returned as it is. The CLI's paged read
  (`finishProcessLogs`) skips the byte ceiling for
  `StreamProcessOptions.Transfer` (the archive stream of `sandbox cp`),
  keeping the page ceiling and the repeated-cursor stop.
- **Blocking runs refuse `stdin="open"`**; `start()` / `session.start()` send
  `keep_logs` `on_exit_ttl` when none is given; an execution timeout of `0` is
  omitted (no deadline); PTYs get `TERM=xterm-256color` unless `env` sets it.
- **Signals are bare names on the surface, `SIG*` on the wire** — the mapping
  lives in exactly one place per SDK (`signal_spec` / `signalWire`), and wait
  results and process metadata strip the prefix on the way back
  (`bare_signal` / `bareSignal`).
- **Process tags are checked before any request.** A `tag` (every create,
  `list()`, `kill_all()` / `killAll()`) is a safe identifier
  (`[A-Za-z0-9._-]`, 1-128 characters, not `.` or `..`; Python
  `process_tag`, TS `processTag`); the kill timeout is seconds, more than 0
  and at most 60 (Python `timeout`, TS `timeoutSeconds`): the toolbox takes
  1-60000 ms and has no unbounded wait, so no value means "no limit", and an
  omitted one uses the toolbox's 10-second default. `kill_all()` /
  `killAll()` raises `UnsupportedOperationError` on macOS and on sandboxes
  without process containment.
- **Process results report what the sandbox reported.** `WaitResult` (and
  `ProcessResult`, `InterpreterProcess`, which extend it) always has a
  normalized `reason` (`unknown` + `raw_reason` / `rawReason` for an unlisted
  or absent one); `exit_code` / `exitCode` and `signal` are optional in every
  case and never filled in by the SDK. `run()` / `session.run()` / `exec()`
  take `RunKeepLogs` and refuse `none`, since they read the output back from
  the log. `stream_logs()` / `streamLogs()` yield the tagged
  `StreamLogEvent` union (`log`, `state`, `warning`, `eof`) and raise the
  typed error of a stream `error` event.
- **Toolbox identities are one camelCase JSON in both SDKs.**
  `ProcessHandleJSON` `{sandboxId, processId, kind?}`, `SessionJSON`
  `{sandboxId, sessionId}`, `InterpreterContextJSON`
  `{sandboxId, contextId, language}`, camelCase only (snake_case keys are
  refused in both SDKs). Handles reconnect through their namespace
  (`process.connect`, `process.connect_session` / `connectSession`,
  `interpreter.connect_context` / `connectContext`), never through a
  constructor or a `from_json`.
- **Construction of toolbox services and handles is internal.** Python
  constructor parameters are `_`-prefixed; TypeScript constructors take the
  `INTERNAL` token from `src/v2/internal.ts` (not reachable through the
  package `exports`) and throw a `TypeError` without it; their published
  declaration is `constructor(token: Internal, ...init: never[])` (the real
  signature is `@internal`): it names only the opaque `Internal` token type,
  never the internal transport or wire inputs (`HttpTransport`,
  `ComputerUseTransport`, axios, generated types), which
  `tests/public-declarations.test.ts` checks in the emitted declarations,
  with an `ALLOWED` list for classes of other areas. Tests import the token
  from the module.
- **Watches are callback-only.** `watch_dir(path, on_event, ...)` /
  `watchDir(path, onEvent, ...)`: callbacks run one at a time and are
  awaited; a failing event or overflow callback ends the watch with that
  error (`exit_error` / `exitError`); a failing exit callback is contained;
  an external `stop()` returns after an active delivery and the exit
  callback finish; a callback (or the exit callback) stopping its own watch,
  or awaiting `wait_for_exit()` / `waitForExit()`, directly or from a task it
  started, does not wait for itself (a per-delivery token: Python a
  `contextvars.ContextVar`, which child tasks inherit, and on the sync client
  the generated twins' `_SYNC_LOOP_VARIANTS` on the bridge loop thread; TS an
  AsyncLocalStorage where the runtime has one, else only the synchronous part
  of a callback or of the exit callback counts: in runtimes without
  `AsyncLocalStorage` (browsers), a callback or `onExit` that stops its own
  watch after an `await` must not await that `stop()`; an external `stop()`
  always waits, in every runtime). The event `type` is an open string (the contract
  declares no enum); an unknown SSE event is skipped without parsing its
  data, and a known one whose data is not JSON is the malformed-response
  error; an SSE block without a `data:` line, or an unterminated final one,
  dispatches nothing. A watch whose stream ends on its own (or is cut short)
  ends with `ConnectionError` (source `SDK`), and a close failure after the
  caller's own `stop()` is not an exit error. The exit callback belongs to a
  watch `watch_dir()` / `watchDir()` returned and runs exactly once; any
  failure before that call returns (a refused connection, an HTTP error, a
  stream that ends or breaks before `start`, a cancellation) is raised from
  it and never calls the exit callback. Callbacks are held until
  `watch_dir()` / `watchDir()` has returned its handle, so after a direct
  `await` a callback can stop the watch through it; when the call runs inside
  another task (Python `gather`, `create_task`, `wait_for` on 3.10–3.11; TS
  `Promise.all` or a later await) or on the sync Python client (its twin
  releases the callbacks once it has built its handle, `_SYNC_AFTER_WRAP`),
  the first events can reach a callback before the caller holds the handle.
  The documented way to stop a watch from an event, in every case, is to
  signal the code that holds the handle and call `stop()` there. Events read
  before `start` are held and delivered after it, at most 4096 events, and the
  stream may send at most 1 MiB before `start`
  (`WATCH_MAX_EVENTS_BEFORE_START` / `WATCH_MAX_BYTES_BEFORE_START`); more
  fails the call with `BadRequestError`. Every SSE reader counts an event's
  bytes as they arrive (Python `SseLineSplitter` over the body's bytes, TS
  `sseMessages` with an `SseBound`), so one never-ending event is bounded:
  before `start` by the watch's remaining budget (every frame counts,
  comment-only heartbeats included; Python `SseLineSplitter.completed_bytes`,
  TS `SseBound.limit(completed)`), otherwise (after `start`,
  process log streams) by the client's `max_response_bytes` /
  `maxResponseBytes`, an event over it `PayloadTooLargeError` (413,
  `PAYLOAD_TOO_LARGE`, `SDK`). Python decodes every streamed body itself
  (`AsyncResponseStream.iter_bytes()` through `_body_limit.decoded_chunks`:
  gzip (also sent as `x-gzip`) / deflate in `DECODE_STEP` pieces, any other
  encoding refused; compressed data that stops before its end raises a
  `ConnectionError`), never
  through httpx's decoders, so a compressed event is bounded too. A process log stream cut short is
  `ConnectionError` too (TS maps body-read failures once, in `sseMessages`),
  and so is one that ends without `eof`: the server ends it with `eof`, so
  an iteration that ends normally always has the whole log.
- **Toolbox results are SDK-owned models.** File info, grep / replace items,
  git status / commits / remotes, system metrics and the
  computer-use results are hand-written (Python frozen keyword-only
  dataclasses, timestamps as aware `datetime`; TS readonly interfaces,
  frozen at run time at every depth with `deepFrozen` from `frozen.ts`
  (live handles, bytes and streams are not), timestamps as RFC 3339
  strings, except the Unix-millisecond numbers `timestamp_ms` / `timestampMs`
  of log frames and filesystem events), as are log pages and bulk-write results; a value a callback
  receives (a watch event) is frozen too,
  with every field the contract requires
  required: a response that breaks the contract in a field the SDK reads or
  returns (a missing required field, a wrong type, a value outside the
  contract's `minimum` / `maximum`, a malformed timestamp, a list or map shape
  the contract does not have, an unparsable bulk-download error part, a
  number a double cannot carry, which `JSON.parse` reads as `Infinity`:
  Python checks every number field at the typed-model boundary with the
  shared `finite_number`) is the malformed-response
  `BadRequestError` (400, `BAD_REQUEST`, source `SDK`, naming the field),
  never a placeholder value; unknown fields are dropped (computer-use keeps
  them in its named `extraFields` bags). A 2xx response that declares JSON
  and does not decode (invalid JSON, invalid UTF-8, the non-standard `NaN` /
  `Infinity` constants) is that error at the transport, whether or not the
  call reads the body (TS reads such bodies as bytes and decodes them
  itself, `decodeResponseBody` in `http.ts`). Only the media type
  `application/json` is JSON (case-insensitive, parameters ignored:
  Python `is_json_media_type`, TS `isJsonMediaType`), and a JSON value may
  nest arrays and objects at most 600 deep (`JSON_MAX_DEPTH`, Python
  `loads_json`, TS `jsonDepth.ts`): the stdlib decoder's own limit depends on
  the Python version and the thread's stack, so the SDKs set one. An error
  response always raises its status's typed error; a body declared as
  `application/json` and nested past the limit is unreadable (no code or details from it, the message says it was
  nested too deeply), as an oversized one is (Python `error_from_response`,
  TS `createAxiosDaytonaError` / `errorFromFetchResponse`).
  `.` and `..` are no path ids: every toolbox id or name in a request path
  goes through Python `path_segment` / TS `pathSegment`.
- **Output is channel-filtered.** `stdout`/`stderr` come from their frame
  channels; rich interpreter outputs split into `results[]`, `logs`, and
  `error`; `execute_result` alone sets `isMainResult=true`; `setup` frames are
  provisioning narration, never part of `output`. The sandbox splits a rich
  payload (`display`, `execute_result`, `error`) larger than one log frame
  into consecutive frames of its channel; every SDK rejoins them until the
  outermost JSON object closes before decoding (Python `_rich_frames.py`, TS
  `richFrames.ts`, Go `interpreter_rich_frames.go`). A frame opens a payload
  only when it starts with `{"` or `{}`. When the log's head is gone
  (`truncatedHead` on the first page read, or a stream `warning`), each
  channel resynchronizes: every frame that opens an object is a candidate,
  and the oldest that closes at the end of a frame as valid JSON is the next
  payload; the frames before it are dropped. At most 8 candidates are kept
  per channel (a new one drops the oldest). A payload open past 32 MiB, or
  one that closes before its frame ends, is dropped and its channel
  resynchronizes the same way; one that ends with its frame past 32 MiB is
  dropped too. A payload that yields no output or error is
  dropped with a warning (Python `RuntimeWarning`, TS `process.emitWarning`
  code `DAYTONA_INTERPRETER_OUTPUT_DROPPED` where the runtime has it, which
  browsers do not, Go the client's logger).
- **Rehydrated code handles are replay/control only.** A serialized
  `ProcessHandle` with `kind=code` still supports `logs`/`wait`/`kill`, but it
  does not yield a decomposed `InterpreterResult` on another worker; document
  rich code outputs only on the interpreter run path.
- **Root aliases exist only for first-guess discovery.** `sandbox.exec(...)`
  delegates to `process.run(...)`; `sandbox.run_code(...)` /
  `sandbox.runCode(...)` delegates to `interpreter.run(...)`.
- **Context-free interpreter runs share state.** `interpreter.run()` /
  `sandbox.run_code()` / `sandbox.runCode()` send no `sessionId` unless the
  caller selects a `context` (handle, JSON identity, or id plus `language`)
  or asks for `isolated`. Repeated runs share state within
  each language. `create_context` / `createContext` is how callers get independent
  state.
- **Explicit interpreter contexts surface loss, they do not self-heal.** If a
  named context is no longer available, `context.run(...)` / an
  explicit-context `interpreter.run(...)` must surface the typed
  `SESSION_NOT_FOUND` error unchanged. The caller decides whether to recreate
  the context and what code is safe to rerun.
- **Every pageable public list returns one envelope page.** Hidden pagination
  loops are forbidden; multi-page traversal lives in explicit iterators
  (`iter()`), each with a cursor-cycle guard; an absent or empty `next_cursor` ends one. Non-pageable list surfaces such
  as `interpreter.list_contexts()` / `listContexts()` stay one-shot arrays.
  The client's `list()` / `iter()` take only a cursor and a limit; filters
  belong to `search()`, whose `states` take SDK states and map to the API's
  status vocabulary at the boundary. `find_by_name` / `findByName` returns
  every match and is the one documented exception to the one-page rule.
  Every iterator walks through one helper per SDK (Python `_pages.py`, TS
  `pages.ts`, Go `page.go`): a page read is retried after a dropped
  connection or HTTP 429 (not `LIMIT_EXCEEDED`) / 502 / 503 / 504, at most
  three reads, waiting at least the retry hint (body or `Retry-After`; a
  hint above 10 s ends the walk), and the error that ends a walk carries
  the failed page's input cursor (`page_cursor` / `pageCursor` /
  `PageCursor`) on a copy, never on the caught error, which
  concurrent walks can share. A new iterator uses that helper.
- **SDK request attribution uses the Daytona header triple.** `X-Daytona-Source`
  (`sdk-typescript`, `sdk-python`, `sdk-python-async`),
  `X-Daytona-SDK-Version`, and `User-Agent: <source>/<version>` on every request.
  Python reads the version from `importlib.metadata`; TS
  from the generated, tracked `src/version.ts` (`npm run stamp-version`; runs
  automatically on `prebuild` so the publish workflow's `npm version` stamp
  reaches the bundle — never hand-edit it). Commit the regenerated file
  whenever the placeholder in `package.json` is realigned: consumers that
  compile the SDK source run no npm hooks, and sdk-ci fails on
  `git diff -- src/version.ts` drift. Browsers keep the
  `X-Daytona-*` pair and drop only `User-Agent`.
- **An image's region is its builder's.** `images.build()`,
  `build_from_context()` / `buildFromContext()` and `pull()` take it as
  `builder_sandbox={"region": "<region>"}` / `builderSandbox: { region }` /
  Go `BuilderSandbox` (CLI `--builder-region`, `--file`
  `builder_sandbox.region_id`). `region` there is the deprecated older name
  (Python `FutureWarning`, TS one process warning, Go `// Deprecated:`, the
  CLI one stderr line per invocation unless `--quiet`), as is
  `image list --region`; two names
  for different regions are refused before any request. On the wire it is
  `builder_sandbox.region_id` only, never a top-level `region_id` (a build
  context's completion keeps its own). One place per language writes it:
  Python `set_builder_region`, TS `builderRegionBody`, Go
  `builderSandbox`, the CLI and its MCP server `regions.BuilderSandbox`. Every `POST /images` sends `X-Daytona-Deprecated`:
  `image-region` when the caller used a deprecated name, else `none`
  (`createFromBuild` and the MCP import included). `image list --region`
  sends `artifact-region-filter` on the command's first search request only.
- **Region is per create, never config.** `region=` / `{ region }` on every
  create and on `find_by_name` / `findByName`; neither the root nor the v2
  config carries a region or reads `DAYTONA_TARGET`.
- **Capacity refusals are retried only on safe requests.** Create-family
  POSTs keep the same idempotency key and body; start and resume POSTs are
  safe to repeat after a refusal. Only HTTP 503 and HTTP 429 other than
  `LIMIT_EXCEEDED` are retried, within the call's wait budget, using the
  server's body or `Retry-After` hint, otherwise 1 s doubling to 10 s.
  The full delay must fit before another attempt is admitted. Retry pauses
  end on client close or caller cancellation; an admitted request keeps the
  same request timeout as a call without retries (unchanged by this policy)
  and its actual outcome. Only refused attempts and
  retry pauses are charged to readiness: measure from the first attempt's
  start to the accepted attempt's start, excluding the accepted request's
  duration. SDK creates retain their server hold and subtract the response's
  `wait_cap_seconds` too. With no refusal, the existing readiness budget is
  unchanged. Create's zero wait, Go `NoWait` and CLI `--no-wait` make one
  attempt. Python/TypeScript lifecycle timeouts of zero leave both retries
  and readiness unbounded, as do values above the timer maximum.
  The CLI applies the
  same rule to sandbox create, start and resume under `--timeout`, never
  with `--no-wait`. No other mutation gains capacity retries.
- **One create method per source.** `create(image)` takes an image name or
  id (or none: no image field is sent, so the server resolves the platform
  default); `create_from_snapshot` / `createFromSnapshot` takes a snapshot and
  no sizing (the snapshot carries it); `create_from_build` / `createFromBuild`
  builds an `ImageBuilder`, bounded by its own `build_timeout` /
  `buildTimeoutSeconds`, then creates from the image. An explicit positive
  create timeout covers the image's wait for a builder and the sandbox's
  wait for capacity for Dockerfile builds, excluding the build's reported run
  time (with no last build reported, the whole image wait counts); omitted or
  `-1` leaves the server default or maximum for the sandbox step only.
  An explicit zero create timeout is refused before build submission.
  For a bare registry import, only `build_timeout` / `buildTimeoutSeconds`
  (Go `BuildTimeout`) bounds the image wait; the full create timeout applies
  to the sandbox step.
  `create_macos` / `createMacos` creates a macOS sandbox;
  `create_gpu` / `createGpu` / `CreateGPU` (CLI `sandbox create-gpu`)
  creates a GPU sandbox from a registered image and leaves the handle's
  class, GPU count and GPU type unset until a read reports them (a GB10
  sandbox is expected to report class `linux`, GPU count 1 and GPU type
  `gb10`). Sizing is one
  `resources` entry (`Resources`, `MacosResources`) in MiB (`memory_mib`,
  `memory_max_mib`, `disk_mib`, `disk_max_mib`, the API's unit); the GiB
  fields (`memory`, `memory_max`, `disk`, `disk_max`) are deprecated in 2.x
  (Python `FutureWarning`, shown by default, TS `@deprecated` + one process warning, Go
  `// Deprecated:`), must convert to whole MiB, and are removed in 3.0. A GiB
  field and its MiB field set together must agree. Reads carry both. A
  create that sets a GiB field without its MiB twin sends
  `X-Daytona-Deprecated: resources-gib` (Python `_uses_gib_sizes`, TS
  `deprecatedResourcesInput`, Go `resourceAxis.markDeprecated`), so the API
  can record which organizations still use GiB; a size in both units (a Go
  `Resources` read back) is not reported. `sandbox.fork()` is the only fork entrypoint.
- **Lifecycle methods wait; create raises for sandbox failure; fork keeps its handle.**
  `start`, `stop`, `pause`, `resume` and `delete` wait for their state
  (`stop` → `stopped`, `delete` → `destroyed`, a 404 during the delete wait
  included) with `timeout` / `timeoutSeconds` (default 60, `0` = no deadline;
  in both SDKs every wait budget of the area, fork's `wait_seconds` /
  `waitSeconds` included, reads a value above the timer maximum, about
  24.8 days, as no deadline too: Python `wait_budget_seconds` in
  `_core.py`, TypeScript `waitDeadline` in `src/v2/options.ts`),
  raising `RequestTimeoutError` (source `SDK`) or
  `SandboxTerminalStateError`. **While the events socket works, a wait reads
  the sandbox over HTTP only to confirm a terminal state, for the final
  check's one batched read, and for the read after a macOS sandbox coming up
  reaches `started`** (`client_rules` in
  `contract/sandbox-events-protocol.json`; Python `_events.py` `WaitHub`,
  TypeScript `events.ts` `WaitHub`, Go `internal/events` plus
  `sandbox_wait_events.go` / `sandbox_wait_confirm.go` / `batch_reads.go`;
  the user-facing statement of these rules is each SDK README's "How waits
  work", which the other docs point to): a target state the socket reports
  ends the wait, except for a macOS sandbox coming up that reaches
  `started`, whose read after the target (below) decides when it succeeds. A target the hub already held when the wait registered ends
  it too, unless it repeats a report a read refuted (then it decides nothing,
  and the new wait judges that stored read: Python `_judge_refuted_repeat`,
  TypeScript `judgeRefutedRepeat`, Go `repeatsRefuted`), and except under
  `confirm_held` / `confirmHeld` (`start()`'s wait and `restart()`'s
  steps), where it is confirmed by re-subscribing the id (as is a wait or
  step that registers while a
  snapshot of the id is on its way, which hides the held state: Python /
  TypeScript `snapshot_pending` / `snapshotPending`, Go
  `WatchLiveness.Pending`): the held target, or a snapshot answering a
  subscribe sent before then, confirms nothing; an answer to a subscribe
  sent since then decides (a snapshot, or the id's per-id `NOT_FOUND`,
  which is ordered with the snapshots and decides by the not-found rules below (the
  learned-endpoint retry, `was_known`)), and so does a live event, a new
  transition (each id keeps the send times of its
  unanswered subscribes, per socket and cleared when it closes, Python
  `sent_at`, TypeScript `sentAt`, Go `entry.sentAt`, paired oldest first: per
  the contract's subscribe semantics, one socket answers an id's subscribes
  in order and may drop a queued snapshot a newer subscribe superseded, so
  the pairing never takes a snapshot as fresher than it is; a per-id
  `NOT_FOUND`, ordered with the snapshots, pops that id's oldest entry; a
  per-id `LIMIT`, which travels apart from them with no order, means one
  subscribe of the id gets no answer and drops the newest entry instead
  (Python `_refused_subscribe`, TypeScript `refusedSubscribe`, Go
  `entry.refused`), so every entry left is at or before the send its answer
  answers and refused retries do not pile up; a `MALFORMED` drops nothing;
  the leftover entry a folded snapshot leaves can cost a later final check
  of the id one read, its own answer pairing with the older send). Every terminal
  state that is not the wait's target, `destroyed` included, whether a frame
  reports it or the hub held it when the wait registered, is provisional
  until the platform commits it: it is confirmed by ONE read while budget
  remains, shared by every wait on the id in the client: Python and
  TypeScript keep it per socket (a move to another socket drops it, and
  the new socket's report is confirmed again; a merge that keeps held states
  does not carry a held report a read refuted, so no wait registering on the
  new socket before its own snapshot is decided by it), Go per client, keyed by
  `sandboxIdentity` (its report key, status and version, is the sandbox's,
  whatever socket carried it).
  Confirming reads (first reads and back-off re-reads alike) that fall due
  within a 20 ms collection window for ids of one socket, through one client,
  go out as one unheld `GET /sandboxes/batch-wait?ids=…` (at most 200
  sandboxes and 11,000 URL-encoded id bytes per request, each id counted
  with its 3-byte `%2C` separator, under the API's 12,288-byte query limit;
  a sandbox counts once whatever the
  spellings its waits use, and the answer reaches every spelling by
  identity: confirmations, refuted reports and their repeats are keyed by
  identity in all three SDKs, so a report under another spelling joins the
  read under way or takes the stored one, and an older version under another
  spelling neither stops nor replaces it), which the API answers at once from
  the same view as the single read; a window holding one id uses the plain
  `GET /sandboxes/{id}`, which also refreshes every detail field.
  The answer decides each id as its plain read would: its item, or, when the
  answer omits it, not found (a read that could not be had when the answer is
  partial, by the same rule as the batched reads below:
  `X-Daytona-Cells-Failed`, an item naming no id, an unrequested item whose
  id decodes to no identity, or any unrequested item beside a requested id
  the SDK cannot decode); a failed
  request is a failed read of each id, never a not-found. A request is
  bounded by the latest budget among its waits when it goes out (taken when
  the window flushes, so a wait that joined during the window counts; Python
  `_confirm_bound`, TypeScript `confirmBound`) and cancelled once every wait
  riding it has left; a request cut short by that bound while a wait that
  joined after it went out still waits is no read for that wait, which
  reads again (Python `_CutShort`, TypeScript `CUT_SHORT`); its answer
  decides only the waits still waiting (Python
  `_confirm_fetch` / `_ConfirmWindow`, TypeScript `confirmFetch` /
  `ConfirmWindow`, Go `confirmRead` / `confirmBatcher`; the macOS read after
  a target stays a plain read: it needs fields batch items lack) (Python `WaitHub._report_terminal`, TypeScript `WaitHub.reportTerminal`,
  per socket; Go `waitObserver.confirmTerminal` through the client's
  `confirmBook`, keyed by `sandboxIdentity`; the read goes through one wait's
  client, and a refusal of that client itself (401, 403, closed) fails only
  that client's waits, the others reading again through theirs; in Go every
  wait on the report while its read is pending is a member of that read,
  `confirmFetch.members` (a wait arriving after it finished takes its stored
  result instead, `stepShared` / `takeShared`), and the read
  runs under the client's context, bounded by the latest deadline among
  its members when it is sent and cancelled when the last one leaves; a
  read cut short by that bound with a member that joined later still
  waiting counts as no read for it, so it reads again), and that
  read decides. Its result belongs to the report and each wait judges it
  against its own targets (Python / TypeScript `_apply_read` / `applyRead`,
  each wait once per read; Go `judged` / `judgedReads`): a target returns, a
  state terminal for the wait that no lag can show (or the reported state
  itself, shown again) raises with the read's state and reason, and any
  other state refutes the report for that wait; the re-reads go on while
  some wait finds it refuted. A wait whose target is the reported state (it
  joined on a repeat of the refuted report) finds it refuted too while a
  read does not show it, a failed read included, so it keeps the re-reads
  going after the waits that refuted it leave (Python / TypeScript
  `_awaits_report` / `awaitsReport`). A late wait that joins on a repeat of
  the refuted report and that the report would end or fail is judged by the
  stored read and restarts the re-reads if they had stopped (Python /
  TypeScript `_judge_refuted_repeat` / `judgeRefutedRepeat`, on
  `_concerns_a_wait` / `concernsAWait`). Likewise, a late wait for which a
  stored read (one that decided every earlier wait) refutes the report
  marks it refuted from then on and starts its re-reads
  (Python / TypeScript `_report_terminal` / `reportTerminal`). Go keeps every
  undecided wait's re-read scheduled, `refutedBy`. The re-reads stop once no remaining wait has the report as
  a target or a terminal state (Python / TypeScript `_concerns_a_wait` /
  `concernsAWait`, checked before each re-read; Go never reads for such a
  wait): the stream decides the others. A read that fails decides only the waits the
  report is a terminal state of. The refuted `(wire status, version)` is kept per id
  (Python / TypeScript `refuted` per socket, Go `confirmReport`, one per
  report, so a read still on the wire for an older report never writes into
  a newer one), cleared when the id is released: frames and held states
  repeating it trigger no read and decide nothing; a frame at least as new
  as the report with a different status, or with the same status and a
  higher version, is a new report, and ends the refuted one's re-reads
  (Python `_dispatch_state`, TypeScript `dispatchState`, Go `dropShared`:
  another key and a version no lower than the report's). While
  a refuted report keeps repeating it is read again on a back-off of 2 s,
  4 s, 8 s, 16 s, then every 30 s (each step lengthened by a random 0–20%
  and never shortened, so no step is shorter than stated; the lengthening is
  drawn once per collection window and taken by every report its requests
  read, so reports read together at the same step fall due together and are
  gathered again: Python
  `_ConfirmWindow.factor`, TypeScript `ConfirmWindow.factor`, Go
  `confirmFetch.factor`; counted from when the last read's answer arrived,
  the same instant for every sandbox one request read, not from when each
  wait resumed: Python `_Confirm.answered_at`, TypeScript
  `Confirm.answeredAtMs`, Go `confirmFetch.answeredAt`; re-reads a late wait
  restarts after they stopped count, in Python and TypeScript, from the later
  of that answer and the restart, and in Go from the last answer plus the
  step (`confirmReport.lastAt`), which is never sooner than one step after
  the answer, the same floor; Python `_CONFIRM_REREAD_S` /
  `_CONFIRM_REREAD_MAX_S`, TypeScript `CONFIRM_REREAD_MS` /
  `CONFIRM_REREAD_MAX_MS`, Go `confirmRereadAfter` / `confirmRereadMax`),
  shared by every wait on the id, because a read may have been answered
  before the platform committed the report and that commit sends no new
  frame: without the re-reads a wait with no deadline (no final check) would
  never end. After the 2, 4, 8 and 16 s steps (four reads in the first
  30 s or so), that costs at most one read per 30 s per id stuck on a
  refuted report (about 13 in five minutes), batched with the others due
  with it, whatever the number of waits. A frame `version_rule` drops (a
  lower version) is no report: it triggers no read and leaves the back-off
  as it is.
  At the final check a snapshot repeating a refuted report counts as no
  frame. With no budget left, or when the read fails with any other
  error, the report itself raises, for the waits it is a terminal state
  of; a wait whose target is the reported state (it joined a repeat of a
  refuted report) is never ended by the report: a failed read decides
  nothing for it, and it goes on to its own deadline (Python / TypeScript
  `_apply_failure` / `applyFailure`, Go `reportDecides`). These raise their
  own error instead:
  refused credentials and a closed client (Python `AuthenticationError` /
  `ForbiddenError` / `ClientClosedError`, TypeScript the same names, Go
  `ErrAuthentication` / `ErrForbidden` / `ErrClientClosed`), for the waits
  reading through that client, the others reading again through theirs; a
  404 (Python / TypeScript `NotFoundError`, Go `ErrNotFound`), except after
  a reported `destroyed`, which it confirms; the SDK's own 400 for a
  response that breaks the contract (Python `_breaks_contract`, TypeScript
  `BadRequestError` of source `SDK`, Go `breaksContract`); and, in Python
  and TypeScript, an unexpected error that is not an SDK error, as it is, to
  every wait on the report (`_apply_failure` / `applyFailure`, which also
  hands a failed read to a wait that registers later). The caller's
  cancellation propagates (Python `asyncio.CancelledError`; Go the
  context's error, the caller's own context deadline included, which also
  wins over a spent budget: `judge`, `reportDecides`; TypeScript waits take
  no cancellation signal). A wait
  whose target is `destroyed` ends on it with no read. A
  bounded
  wait whose socket is deciding it (a wait read in batches then, events off
  included, has no final check: Python `_final_check` returns on
  `sock.reading`, TypeScript `finalCheck` likewise, Go `onTimer` while the
  wait is a batch member) re-subscribes once more when min(15 s, budget / 4) of it is left, ±10%
  (the final check, batched into the next subscribe frame), and only if the
  id's own answer to it (a snapshot or a per-id NOT_FOUND answering that
  re-subscribe) does not arrive within min(the pong deadline 10 s, half the
  budget left), counted from when the re-subscribe went out (Python
  `_subscribe_sent`, TypeScript `whenSubscribeSent`, Go
  `WatchLiveness.SentAt`), or the re-subscribe does not go out within that
  same window counted from when it was queued while the socket has no open
  connection (the unsent read, below), or that answer is a snapshot repeating a refuted
  report (it counts as no frame), or the id is refused with `LIMIT` meanwhile (it
  then reads at once: Python / TypeScript `limited_at` / `limitedAt`, Go
  `WatchLiveness.Limited`; a reconnect keeps the refusal for the waits that
  have not handled it, while it clears the socket's per-id cooldown), is the sandbox read once, through the batched
  reads, inside the budget, unheld (no target and no `timeout_ms`: the
  sandbox as it is now; Python / TypeScript `read_once` / `readOnce` places
  it in the unheld batch, Go `waitObserver.unheld`; a new batch's first
  read gathers the final checks that fall due within 5 ms of each other, at
  most 50 ms and never past half the budget its earliest wait had left:
  Python / TypeScript `_gather_until` / `gatherUntil` for a batch a final
  check opened, Go `batchSlot.gatherUntil` for every new batch), judged by the socket that holds the id then
  (Python `final_check_schedule`, TypeScript
  `finalCheckSchedule`, Go `finalCheckSchedule`). The unsent read is for a socket
  with no open connection only (one that dropped and whose reconnect hangs,
  its next connect not far enough away to read in batches): it is checked
  when the window ends and again whenever a connection closes later with
  the re-subscribe still unsent (Python `_subscribe_sent`'s `send_by` and
  `sock.ws is None`, woken by `_signal_subscribes`; TypeScript
  `whenSubscribeSent`'s `sendBy` and `isOpen`, woken by `notifySubscribes`,
  its guard armed again when a timer fires before a fractional deadline; Go
  `waitObserver.sendBy` and `checkUnsent` with `WatchLiveness.Open`, woken by
  the Reading channel, which a connection's opening or closing closes too).
  While a connection is open, the delay is the client's own pacing (the
  subscribe flush, the token bucket, a busy loop): the check waits for the
  send, and its window runs from it, so an open, answering socket makes no
  read (one stuck in write back-pressure is replaced by the liveness ping,
  and then has no open connection). A final-check re-subscribe whose window
  is shorter than the 50 ms subscribe flush delay brings the next flush
  forward to now, but never sooner than 50 ms after the socket's last flush
  (Python `_enqueue_subscribe_ids(within=…)` with `last_flush_at`,
  TypeScript `enqueueSubscribeIds(…, withinMs)` with `lastFlushAt`, Go
  `Resubscribe(within)` → `flushNow`): an isolated short window goes out at
  once, and a burst keeps the old cadence. Each connection runs at most one
  subscribe flush per 50 ms, whatever asked for it (Go gates every flush
  path in one place, `session.flushDue`: new watches, the subscribe
  budget's deferral, the stale sweep, the refused-id retries, reconcile, a
  final check; a new connection starts unpaced, the server's frame bucket
  being per connection; Python and TypeScript pace the flush's start, when
  it takes its pending ids, and send the sweep, once a second, and the
  refused-id retries, one batch per 2 s, as their own frames; there a flush
  that then waits for the subscribe budget sends right after the one before
  it, so the pace bounds flush starts, not frames). A flush's subscribes
  and unsubscribes go out in frames of at most 1,000 ids (and at most
  65,536 bytes), its unsubscribe frames first, freeing the server's
  per-socket subscription capacity, and its subscribe frames right after;
  the subscribe budget (a 32,000-id burst,
  then 8,000 ids a second) bounds the subscribe frames past the first
  burst, and only ids subscribed earlier are unsubscribed (a new connection
  sends none: the server forgot the old one's). Measured against a fake
  server that enforces its bucket: at most about 85 frames in any second
  for the worst mix driven (20,000 leaving waits, 20,000 arriving 300 ms
  waits and 1,500 due refused-id retries, Go), 39 to 52 for 40,000 waits
  arriving with 1,000 short waits after them (about 40, 32 of them in one
  100 ms, the first burst, when the short waits arrive together, Python and
  TypeScript; up to 52 when they arrive 1 to 5 ms apart, Python), and 20
  subscribe frames, about 40 with their unsubscribes, for 10,000 short
  waits a millisecond apart (all three); a churn of 20,000 leaving and
  20,000 arriving waits just after the 60 s reconcile, with pings
  answered, peaks at 60 (TypeScript) and 61 (Python, Go) with 33-character
  sandbox ids. Measured in these runs: about 85 (Go), 61 (Python),
  60 (TypeScript); under the server's 100 a second with its 100-frame
  burst, and nothing refused. These are examples, not maxima: later
  reviews built worse mixes in Go (LIMIT retries with four waves of
  200 ms waits), measuring 89 frames in a sliding second at 33-character
  ids and about 130 at 87-character ids (131 and 132 in two runs, 133 at
  90), still with nothing refused (the burst plus its refill, as below). The figures above
  are with 33-character sandbox ids. The frames stay under the server's limit, with nothing
  refused, for sandbox ids up to 87 characters: a frame carries at most
  65,536 bytes, so longer ids split every flush into more frames, and the
  same churn reaches 96 to 99 frames a second at 87 characters in every SDK, 100 at 88 (Go)
  (counting Go's own control frames, pongs and pings, and 1,500 LIMIT
  retries as well: 109 and 111 frames in a sliding second at 87 and 88
  characters, with nothing refused: the server's bucket holds a 100-frame
  burst and refills at 100 frames a second, so one sliding second can
  carry up to about 200 frames when the burst was full at its start), and 146 to 160
  at 155 characters, where the server refuses 10 to 12 frames (the SDKs
  pace subscribe ids, not frames); a churn of 200 ms waits at 155
  characters refuses more (measured: 34 frames in Python, 10 to 33 in
  TypeScript, 12 to 50 in Go). No extra rows; a burst can take one
  more frame than it would have without the forward flush. The window
  runs from the first queueing, and a move before the send keeps it while
  the new socket sends nothing; once the re-subscribe goes out on the new
  socket, Python and TypeScript start a new check there, with a new window,
  while Go keeps the first `sendBy`. Every SDK reads at most once, inside
  the budget. Another id's frame, a pong
  and a socket opening do not count (Python / TypeScript `answered_at` /
  `answeredAt`, the send time of the latest subscribe an answer paired with;
  Go the watch's `Update.Answered`). When routing moves the id to another
  socket during the check, the check starts over there: a send or an answer
  of the target socket (its own watches') answers none of this wait's
  requests (Python `_final_check_on`, TypeScript `finalCheck`, Go
  `checkMoved` / `WatchLiveness.Moves`). A close ready together with a
  result wins over it in every SDK, and so does a cancellation in Python and
  Go (TypeScript waits take no cancellation signal).
  Once sent, that read stays one until it is answered, whatever the
  socket does meanwhile (no socket deciding, then the socket back): its
  answer ends it, and the waits go on with held batched reads only if no
  socket can decide then (Python / TypeScript `_end_read_once` /
  `endReadOnce`, Go `endOnce`); it is never read twice (Go's batch drops a
  `once` member with its round's answer or failure, `batchMember.once`).
  That read is not retried: an answer that omits the id with
  `X-Daytona-Cells-Failed` ends that read without concluding the sandbox is
  missing, leaving the wait to run out with that unread read (503
  `SERVICE_UNAVAILABLE`, source `SDK`) as the timeout's cause, a transient failure of it leaves the
  wait to run out with it as the timeout's cause, and any other failure ends
  the wait with that error, as for every batched read. Liveness: one ping after 5 s of socket silence, and
  no frame within 10 s of it closes the socket and reconnects; its waits stay
  registered and are resubscribed. A waiting id the socket has not heard
  about for half its wait's age, at least 1 s and at most 3 s, is
  re-subscribed (the stale sweep); the ceiling is 15 s once it has been
  watched for a minute (Go `staleThreshold`);
  each re-subscribe costs the server one snapshot row. Subscribes respect the
  server's limits (at most 1000 ids and 65,536 encoded bytes per frame,
  compact JSON; 8000 ids/s with a burst of 32000, a token bucket per socket,
  refilled to the full burst when a socket opens, that, once spent, defers
  the next flush until min(1000, deferred) tokens have accrued); a socket's
  subscribe and unsubscribe frames go out one batch at a time, in order
  (Python `send_lock`, TypeScript `sendChain`), so an unsubscribe never
  overtakes a subscribe still waiting for budget. **When no socket can
  decide** (the mint answers 404, or 501 `WORKLOAD_PLANE_ELSEWHERE`, both
  permanent for that socket (any other 501 is a failed connect and is
  retried), three connects in a row failed, or `DAYTONA_SANDBOX_EVENTS=0` / events off;
  whenever the socket is not open and
  its next connect is more than 1 s, the batch minimum interval, away, for a
  retry hint, a refused mint or the reconnect back-off (Python / TypeScript
  `_pause_before_connect` / `pauseBeforeConnect`, Go `readWhileConnectAway`);
  and from a reconnect until the new socket's first frame; a socket that
  refuses the credential three times in a row (three closes with code
  `4401` in a row; its first frame, or a close or failed connect of another
  kind, resets the count, while a refused mint (429) leaves it as it is;
  the first two are retried after the reconnect back-off with no batched
  reads, and since a refusal does not reset the count, a wait that starts
  later tries the stream again, and a `4401` on that connect, with no
  frame and no close or failed connect of another kind in between, ends
  it) is
  the exception in Python
  and TypeScript, which end its waits with `AuthenticationError` (401
  `UNAUTHORIZED`, source `SDK`) and read nothing (`_MAX_CREDENTIAL_REFUSALS` /
  `MAX_CREDENTIAL_REFUSALS`), while Go moves them to the batched reads for
  the rest of their wait, where the API's own refusal ends them, and tries
  the stream again after the fallback window (60–72 s), for waits that
  start later; the refusal does not reset the count (a frame, or a close
  or failed connect of another kind, does), so a `4401` on that connect
  moves those to the batched reads at once (`reconnect.go`: `releaseAll`, `retryAt`); a mint refused with 401 or 403 ends the socket's waits
  with that error in Python and TypeScript (`_AuthError` / `AuthErrorInternal`),
  while Go marks the socket permanently unavailable and reads them in
  batches, where the API's own refusal decides (`eventsFailure`)), the waits
  are read together with `GET /sandboxes/batch-wait?ids=…` (at most 200
  sandboxes and 11,000 URL-encoded id bytes per request, each id counted
  with its 3-byte `%2C` separator, under the API's 12,288-byte query limit,
  which refuses a longer query string; each SDK counts an id's bytes as it encodes it, Python
  `quote(id, safe="")`, TypeScript `encodeURIComponent`, Go
  `url.QueryEscape`, which agree on every character a canonical sandbox id
  can hold and differ only for punctuation such as `!'()*` or a space, each
  at least as long as what its own HTTP client sends), grouped by the socket endpoint each id would ride (the
  learned `X-Daytona-Cell` value, else its region tag), so one held request
  never mixes endpoints: waits for one status share a request held for it (`wait` or
  `wait_exact`, as below; `timeout_ms` 30000 or the shortest remaining budget
  in the batch), waits for several statuses share an unheld one. An id
  whose last read showed a state the server answers a held read at once on
  (a loose `wait` on `stopping` / `stopped` / `deleting` / `deleted` /
  `failed` / `lost`, `wait_exact` on `failed` / `lost`) but that its waiter
  does not take moves to the unheld group, so one such id does not turn a
  held request into polling (Python `_answered_at_once`, TypeScript
  `answeredAtOnce`, Go `answeredAtOnce`). A batch is re-issued no sooner than
  1 s after its previous request went out (timed from the send, after its
  credential resolved, not from when the round was scheduled: Python
  `RequestSpec.on_send`, TypeScript the adapter's `daytona.onSend`, Go
  `apiRequest.OnSend`), growing to 2 s while none of its
  sandboxes changed (each round's interval lengthened by 0–20%, never
  shortened, so 1 s stays a floor: Python `_batch_spread`, TypeScript
  `batchSpread`, Go `batchRounds.spread`); a wait that joins an idle batch
  wakes it, and its next round is due 1 s, lengthened by 0–20%, after the
  previous one went out rather than after the grown interval (Python `_BatchSlot.wake`, TypeScript
  `BatchSlot.wake`, Go `batchSlot.wake`); a transient failure backs off
  (200 ms doubling to 5 s, lengthened the same way, counted from when the
  failed request went out, and never sooner than the retry hint counted
  from when the failure arrived: Python `retry_not_before`, TypeScript
  `retryNotBefore`, Go `batchRounds.notBefore`); after an answer that
  arrives once the next round was already due (a read held past its
  interval, changed or not, so a held read's first renewal too), the next
  round also waits the round's lengthening, (spread − 1) × the interval,
  from when that answer arrived (at most 0.4 s; it would otherwise be
  re-sent at once, and clients refused together would renew in step; a
  newcomer's round is not delayed: Python / TypeScript `quiet_until` / `quietUntil`, Go
  `batchRounds.quietUntil`), and a 429 / 503
  with a retry hint holds every batch of the client back until it has
  passed, each other batch resuming up to 10% of the hint later and the
  batch that got it up to 20% later (its own back-off lengthening); one without a
  hint holds its batch until the next round (the round's interval from when
  the failed request went out). A wait that
  registers while its query's batch is on the wire joins that batch: once
  1 s, lengthened by 0–20% (the round's spread), has passed since the
  request began (at once if it has), the request is cancelled and re-issued with the newcomers, so staggered waits still share
  one held request per batch (at most 200 sandboxes and 11,000 URL-encoded
  id bytes, each id counted with its 3-byte `%2C` separator, under the API's
  12,288-byte query limit)
  and query (Python `_BatchSlot.joined` /
  `_read_round`, TypeScript `raceJoin`, Go `batchSlot.joined` /
  `readJoinable`); a newcomer on a sandbox the request on the wire already
  carries, once it has gone out, whose budget outlasts that request's hold,
  rides it instead: no re-issue, and the answer reaches it too (Python
  `_rides_request` / `_answered`, TypeScript `ridesRequest` /
  `answeredWaiters`, Go `batchSlot.rides` / `answeredMembers`; the riders are
  recorded as they join, `riders` in all three, and only they and the waits
  the request read take its answer, so a newcomer that signalled a re-issue
  never takes an answer that arrives before the re-issue cancels the
  request), except a
  wait that answer could mislead because it may predate the wait's own
  operation: one confirming held states (`start()`'s wait, `restart()`'s steps) or one with a
  terminal state a lagging read can show (an operation's own failure state,
  such as `started` for a pause or `stopped` for a resume), and the
  event-stream final check's one read, which reads the sandbox as it is after its
  re-subscribe went unanswered; those re-issue as before (Go
  `sandboxWait.mayRide`, or a final read's `noRide`; Python / TypeScript
  `read_once` / `readOnce`); a Go answer also takes the
  members it decides out of their batch at once (`batchReader.settle`), as
  Python and TypeScript settle theirs, so no extra round follows it; idle
  batches of one query also merge before their next
  round. A batch counts sandboxes, not waits: its limits and id bytes are
  charged once per sandbox identity, a wait on a sandbox a batch already
  reads joins it at no cost, and the cost is released when the sandbox's
  last wait there leaves (Python `_BatchSlot.ids`, TypeScript
  `BatchSlot.ids`, Go `batchSlot.ids`), so 1,000 waits on one sandbox are
  one request carrying one id. Answers are matched to waits by identity, not spelling: the API
  accepts a sandbox id as a UUID (32 hex digits, the hyphenated form, that
  form in braces, or that form after a lower-case `urn:uuid:`; hex digits in
  either case) or base58 of its 16 bytes, with or
  without `sbx_` and the region tag, and answers with its canonical spelling
  (Python `sandbox_identity`, TypeScript `sandboxIdentity`, Go
  `sandboxIdentity`). An id too long for any request (more than 10,997
  encoded bytes: the 11,000-byte id budget less the 3-byte `%2C` separator,
  which is below the subscribe frame's limit), and a well-formed id of
  another kind (`vol_`, `img_`, `snap_` or `fn_` plus base58 of a UUID, with
  or without a region tag, a separator needing a non-empty tag after it:
  Python `other_kind`, TypeScript `otherKind`, Go `otherKind`), are refused
  with a `BadRequestError` (400 `BAD_REQUEST`, source `SDK`), whether or not
  a region tag follows, by every wait and lifecycle call before any request
  (the API refuses a read of the untagged form with 400 and treats a tagged
  one as a sandbox it does not find) (Python / TypeScript
  `refuse_unreadable_id` / `refuseUnreadableId` at each lifecycle method and
  in the hub's `wait`; Go `newWait`, `NoWait` included). The API refuses a whole
  batch-wait with 400 when one token is an id of another kind, and such an
  id, with no region tag, would share a batch with every untagged sandbox
  id. An id the response omits is not found (`destroyed` for a delete),
  unless the response carries `X-Daytona-Cells-Failed` (the API could not
  read some endpoints), an item that names no id (skipped: no wait can tell
  it answers it), or an unrequested item whose id decodes to no identity
  or that sits beside a requested id the SDK cannot decode (the API may
  decode that spelling and answer it canonically):
  then the id is unknown and is read again in the next round. An item that
  names its id and breaks the contract fails only its own wait. A batch
  request follows the single-read retry policy: a transient failure (no
  response, a client timeout, a 429, a 5xx other than 501; batch-wait never
  answers `LIMIT_EXCEEDED`) is retried in the next round after the shared
  retry hint; any other answer that is not 2xx (401, 403, any other 4xx,
  501) ends that batch's waits at once with that error, the
  event-stream final check's read included, and is never a not-found: a 404 of the request
  itself (an API or a proxy that serves no batched reads) is raised as a
  501 `NOT_IMPLEMENTED` of source `SDK` (Python `NotSupportedError`,
  TypeScript `NotSupportedError`, Go `ErrNotImplemented`, none of them a
  not-found; Python `_batch_route_missing`, TypeScript `batchRouteMissing`,
  Go `batchRouteMissing`), so a delete never reports `destroyed` and a wait
  never raises not-found because of it.
  Sockets keep learned endpoints (`X-Daytona-Cell` values) and region tags
  apart, in all three SDKs: a socket's key is its kind and its value
  (Python `_SocketKey(value, learned)`, TypeScript a `SocketKey` string of
  the kind's letter, a colon and the value, Go `endpointKey{value,
  learned}`), so a learned value equal to a region tag is still its own
  socket, and a region tag's socket serves only that region. A region that
  learns a new endpoint moves only its own sandboxes off the previous
  endpoint's socket, which stays while another region still uses it
  (Python `_rekey_socket`, TypeScript `rekeySocket`, Go `Hub.Learn`).
  A NOT_FOUND frame from a learned endpoint's socket is no answer, whatever
  `was_known` says. Whether the socket is one is its key's, never the
  region map, so every NOT_FOUND from it is handled alike, also after the
  first one changed the map: the client forgets the region's endpoint if it
  still names that socket, and moves every subscription of the NOT_FOUND
  id's region on that socket to the region's own socket (its region-tag
  key), which subscribes them in its next flush (one batch, no per-id
  frames); subscriptions of other regions sharing the socket stay (Python
  `_dispatch_not_found` / `_retry_region`, TypeScript `dispatchNotFound` /
  `retryRegion`, Go `session.retryRegion`). The region's socket decides its
  own NOT_FOUND by the rules that follow, so a sandbox is re-placed once.
  Nothing the old socket held about a moved id goes with it, and a later
  frame of the old socket for one (a NOT_FOUND, a snapshot) decides
  nothing: the id is no longer its subscription. Only a NOT_FOUND from a
  region's own socket takes the rules that follow.
  A NOT_FOUND frame with `was_known=false` on a healthy socket moves that wait
  to the batched reads, unless the SDK itself has already seen a real
  snapshot or event for the id under that spelling (its own knowledge
  outranks a stale echo, as the contract's `error_not_found` says): that
  NOT_FOUND is terminal (Python `_known`, TypeScript `known`, Go the hub's
  `remember`, each kept per spelling, as the subscribe frame's `known` flag
  is; for a spelling not seen, the batched reads match by sandbox identity
  and decide the same way). A batched read decides at once (target returns,
  terminal raises with the read's state and reason); batch-wait items are
  sparse (no labels, lifecycle policy, spot fields, macOS boot mode or
  reservation; the run timestamps come as null), so the handle
  takes its state, its error message when the item sends the field (the
  API always sends it, null when no failure is recorded, so a null clears
  the handle's, as a frame without one does; omitted it keeps the handle's),
  and every other field it carries (present and not null) replaces the
  handle's, while an omitted or null one keeps it (Python `AsyncSandbox._adopt_batch_item` / `_BATCH_ITEM_FIELDS`,
  TypeScript `adoptBatchItem`, Go `mergeBatchItem`); a toolbox proxy URL,
  absent from batch items, is validated and adopted only when present. The socket is tried
  again 60 s after three failed connects in a row (the count starts over on
  a socket's first frame, not when it opens: one that opens and then sends
  nothing still counts; Python `consecutive_failures`, TypeScript
  `consecutiveFailures`, Go `session.failures`), lengthened by a random 0–20%
  (Python `_fallback_retry_pause`, TypeScript `fallbackRetryPauseMs`, Go
  `fallbackRetryDelay`); a 429 from the mint or from the upgrade (the socket
  cap) is no failed connect: each wait is the larger of the `Retry-After`
  lengthened by a random 0–20% and a full-jitter draw of the reconnect
  back-off (250 ms doubling to 30 s; Python `_mint_refused_pause`, TypeScript
  `mintRefusedPauseMs`, Go `mintRefusedDelay`), so a fleet refused together
  does not retry together; the count resets only when a socket opens, and
  the waits are read in batches meanwhile only while the next mint is more
  than 1 s away. A reconnect after a failure waits out the whole of the
  server's retry hint; only the backoff is capped. A batched result that
  arrives once the budget is spent does not end the wait (Go checks the
  deadline first, as the Python and TypeScript timers settle it). Every `SandboxTerminalStateError` carries the wire status it
  knows as Python `raw_state`, TypeScript `rawState` and Go `RawState`, and one raised from a read or a
  reason-bearing frame the reason too (`failed` and `lost` share the public
  `error`, so a reason read for one never labels the other); a slim terminal
  frame borrows the reason of a matching full read for the raised error only.
  Whichever path raises it (a confirming read, shared, stored or joined late;
  a batched read; the final check's read; a spent budget with the report
  unconfirmed; a restart step; a refuted report's re-read), it names the
  lifecycle call as `operation` and reads `<operation> did not complete:
  sandbox <id> is <state>[: <reason>]`: the hub raises it without one, and
  the handle's call rebuilds it with its name (Python `_with_operation`,
  TypeScript `waitForState`'s `operation`; Go `sandboxWait.operation`, set by
  `newWait`). Every terminal-state error also carries the sandbox id as
  Python `sandbox_id`, TypeScript `sandboxId` and Go `SandboxID`.
  Create raises if the sandbox fails before it starts, or disappears during
  the accepted create wait;
  fork keeps the handle on any SDK wait error.
  A wait for `destroyed` whose terminal states are only `destroyed` / `error`
  (`delete()`, `wait(until="destroyed")`) holds its batched reads with
  `wait_exact=deleted` (Python `wait_query_key`, TypeScript `waitQueryKey`, Go
  `sandboxWait.waitQueryKey`). A wait for `stopped` alone (`stop()`) holds
  them with `wait_exact=stopped` once a read or an event showed `stopping`,
  which the loose form answers at once; before that the loose form stays, so
  a deletion already under way is seen at once. The handle takes the frame's
  state and error message verbatim, in all three SDKs (a frame without one
  clears the handle's; a terminal frame's state is taken at once, and the
  confirming read then replaces it;
  only a 404 during a delete, which carries no error information, keeps a
  message held with `destroyed`); its other fields are as of the last read,
  among them those that do move on a transition: `spot_evicted_at` (set on an
  eviction, cleared by start and resume), the lifecycle-policy deadlines and
  the activity clock. The SDKs neither read for them nor clear them
  themselves. The one exception is a macOS sandbox coming up: `start()`,
  `resume()`, and the create and fork waits (Python `read_after_target`, TypeScript `readAfterTarget`,
  Go `sandboxWait.readAfterMacOSTarget`), whose boot mode and reservation
  change and are in neither a frame nor a batch-wait item: one plain HTTP
  read (`GET /sandboxes/{id}`, never batched) follows a report of
  `started`, whether a frame or a batched read reported it, while budget
  remains (a fork that ends `paused` or `stopped`, and `destroyed`, are not read;
  neither is any target of `wait()`, and `restart()` is refused for macOS). The class is checked when the
  report arrives, so a handle built from an id alone (a by-id `start()` or
  `resume()`)
  reads only when a read during the wait reported it macOS. Once the target
  was observed, a failed read there does not turn that success into an error;
  a read that succeeds decides: a target returns, a state terminal for that
  wait that no lag can show (`destroyed`, `error`, and `destroying` unless the
  wait targets `destroyed`) raises with the read's reason, and any other state
  polls on (through the same single-sandbox reads, spaced by `PollSpacing` /
  `pollSpacing`: 200 ms doubling to 2 s while the wire status stays) under
  the same deadline. A target the hub resolves from a state it already held is
  trusted like a fresh frame: a stale held target (another caller moved the
  sandbox and its frame has not arrived) can end a wait early, an accepted
  residual risk, except in `start()` and `restart()`. `start()` sends
  `POST /sandboxes/{id}/start` at once, with no read before it, no local
  no-op for a running sandbox, no joining of another caller's start and no
  wait for a stop or pause to settle: the API decides, and its typed refusal
  (a conflict for a running or transitioning sandbox) propagates unchanged.
  A paused sandbox cold-boots from disk, its saved memory and processes
  discarded; `resume()` keeps them. Go `NoWait` and CLI `--no-wait` return
  once the request is accepted. Otherwise the wait for `started` gets the
  full budget counted from acceptance, less time spent on any refused
  attempts and retry pauses, with the default terminal states
  (`stopped` and `paused`, which an early read may still show, are no
  failures of it: a sandbox that stays in one runs the budget out), and
  runs with `confirm_held` as restart's steps do (below). `restart()`
  (`POST /sandboxes/{id}/restart`;
  Python `timeout`, TypeScript `timeoutSeconds`, default 60 s counted from
  acceptance, `0` = no deadline, no no-wait form; Go `LifecycleWaitOptions`,
  `Timeout` 0 = the 60 s default, `NoWait` returns once accepted,
  `WaitForever` removes the SDK deadline; CLI `--timeout` / `--no-wait`)
  branches on the acceptance's `status` (a waiting call with no `status`
  string is `BadRequestError` 400 `SDK`, CLI exit 1; Go `NoWait` and CLI
  `--no-wait` do not read it). `running` is a GPU sandbox that reboots in place and stays
  `running`: no state wait; the toolbox's `GET /version` is probed (at most
  every 0.5 s, each probe bounded by 10 s and the time left, none sent once
  no time is left (TypeScript: under 1 ms), transient
  failures retried with the read-retry back-off; Python
  `_await_rebooted_toolbox`, TypeScript `awaitRebootedToolbox`, Go
  `awaitRebootedToolbox`, CLI `toolbox.WaitReachable`) until it answers; a
  `SANDBOX_NOT_RUNNING` or `SANDBOX_START_FAILED` answer (the latter after a
  reboot that failed) gets one read of the sandbox, which raises
  `SandboxTerminalStateError` (operation `restart`; CLI exit 6) unless it
  shows the sandbox up (SDK state `started`, the CLI's raw status
  `running`), else the toolbox's error; a handle with no toolbox URL reads the
  sandbox first. Any other status is a stop and a start, whose
  steps (left `started`, start begun, `started`), and `start()`'s wait, run
  with Python `confirm_held`, TypeScript `confirmHeld`, Go
  `sandboxWait.confirmHeld`: a target frame received during a step ends it;
  a target the hub held when a step registered (Python and TypeScript read the hub's held state when the
  step registers, Go `stateObservation.Held`) is confirmed by re-subscribing, since a restart
  ends in the state it began in (and a start's held `started` may be from
  before its request), and a snapshot answering a subscribe sent
  before the step confirms nothing; a terminal state, live or held,
  `destroyed` included, gets the shared confirming read as for any wait. `error` / `destroying` /
  `destroyed`, and `stopped` / `paused` once the wait has seen the start
  begin, raise `SandboxTerminalStateError` (CLI exit 6); a start refused or
  failed before the wait sees it begin, which leaves the sandbox `stopped`,
  runs the wait out, as does a stop and start between two observations.
  Refusals: 409 is `NotSupportedForClassError` / `ConflictError` (Go
  `ErrNotSupportedForClass` / `ErrConflict`), 402 is `OrgSuspendedError` /
  `ProjectBudgetExceededError` (Go `ErrOrgSuspended` /
  `ErrProjectBudgetExceeded`), 503 is a restart that could not start or, for
  a GPU sandbox, one still under way (documented as: check the sandbox
  before retrying, since a retry reboots it again). An operation's own failure state (`started`
  for a pause, `stopped` for a resume, `stopped` / `paused` for restart's
  last step) is also the state
  before it, which a lagging report shows; the confirming read decides it.
  When batched reads decide instead, the server holds a loose `wait=paused`
  on `started` and `wait=running` on `paused` for the whole slice, so such a
  failure is reported up to one 30-second slice later; a loose `wait=running`
  answers `stopped` at once, so a lagging `stopped` row can still fail a
  resume or restart's last step (an accepted residual risk). A closed client's waits raise `ClientClosedError` (Go
  `ErrClientClosed`), the events hub's included.
  **Fenced wakes.** When the acceptance of `start()`, `resume()` or
  `restart()` carries the sandbox's `version` (Python `wake_version` on the
  predicate, TypeScript the wait's `wake.fence`, Go `sandboxWait.wake`), the
  rules above change for that wait (and the stop-and-start restart's steps):
  an observation whose `version` is below the fence is ignored and never
  applied to the handle; a `stopped` / `paused` observation that carries
  `start_pending` decides by it (`true` keeps waiting, a macOS cold start
  included; `false` ends the wait with `QueueTimeoutError` when `last_error`
  is `QUEUE_TIMEOUT` or the event's `cause` is `start_timed_out`, else
  `SandboxTerminalStateError` with the sandbox's error). An events frame that
  would end the wake that way, held or live, is first confirmed by one unheld
  read of the sandbox, which decides instead (in all three SDKs; a sandbox
  another caller started meanwhile ends the wait at its target); a confirming read at
  the report's status and exact version that omits the start's fields keeps
  the report's. Batch-wait items carry `version`, `start_pending`,
  `start_timeout_at` and `last_error` (version 0 on an overlay
  mismatch), so a fenced waiter is batched like any other (events off, a
  refused or failing socket, the final check, confirming reads), in rounds
  that are never held (a `wait=running` hold need not answer the sandbox's
  return to rest; a batch carrying a fenced waiter is unheld). The one rule,
  identical in all three SDKs: a batch-wait item (in flight, stored, polled
  or confirming) serves a fenced waiter iff it carries `start_pending` (a
  boolean) and `version > 0`; the waiter then judges it by the item's own
  wake fields. Those replace the handle's where the item carries them
  (`last_error` sent as an explicit `null` clears the handle's, and
  `start_pending: false` or a `started` item clears the deadline), an omitted
  one keeps the handle's, and none is taken when the item is older than the
  max(wake, stop) version. Otherwise (no boolean `start_pending`, an older server;
  version 0 or none; a failed batch; an omitted id) the waiter makes its own
  unheld `GET /sandboxes/{id}`, which decides instead, under the ordinary
  read retry policy. A spent budget raises the "still waiting to start; … call
  stop() to cancel" timeout. The 202's `start_pending`, `start_timeout_at`
  and a cleared `last_error` are applied to the handle at acceptance
  (`NoWait` included), and a `running` observation clears `start_pending`.
  A stop whose 202 answers `paused` (it cancelled a resume no runner had
  taken) waits for `paused`, and every accepted stop clears the pending
  start. Start and resume keep the capacity retry above; restart does not
  retry. Without a `version` the rules above apply unchanged.
  Once the create REQUEST has succeeded, `create*()` raises
  `SandboxTerminalStateError` with operation `create` for `error`,
  `destroying` or `destroyed`, including a terminal create response with
  `wait_seconds` / `waitSeconds` set to zero. Not found during the wait counts
  as `destroyed`. Go returns the accepted non-nil handle together with the
  error. A spent budget or a failed SDK read still returns the handle.
  A failed sandbox retains its name-derived idempotency key until deleted,
  so the same named create request (same options) at the same regional API
  endpoint returns the same failure until the caller deletes it. Changed
  options give 409; an explicit idempotency key wins over the name-derived key.
  `fork()` returns the handle however its wait ends with an SDK error:
  budget spent, terminal state, or a failed read (any `DaytonaError`).
  The fallback batch rounds retry a transient failure
  within the budget; the wait itself does not retry the confirming reads
  or the final check's read. Below the wait, Go's transport alone sends a
  lone confirming read (a plain GET) again after an HTTP/2 stream reset, as
  it does every ordinary read (see the Go paragraph of the parity
  contract). A
  raised create or fork means the request itself failed, except for
  a create's `SandboxTerminalStateError`,
  `SandboxCreateRequestTimeoutError` and `SandboxCreateConnectionError` (they
  carry the idempotency key because a sandbox may exist), caller
  cancellation (Python and Go; TypeScript's create and fork take no
  cancellation signal), and an unexpected non-SDK error during the wait. The lifecycle methods do not
  pre-check support by class or persistence: the API decides; `fork()` still
  needs the class, because its wait target depends on it. The target comes
  from the source read just before the request (Python `_fork_wait_targets`,
  TypeScript `forkWaitStates`, Go `forkWaitTargets`): `started` for a source
  read `started`; for a `paused` one, `paused` when the source is Linux and
  the fork keeps memory (`memory` not false, the default), else `stopped`
  (macOS, or `memory` false); `stopped` for a `stopped` one. A source read
  while it moves (`queued` / `creating` / `starting`, `pausing`, `stopping`)
  counts as the state it moves to, which is the state the API forks it from
  (a read can lag a transition the API already saw). A source read as
  `unknown`, `error`, `destroying` or `destroyed` waits for the first of
  `started`, `paused` and `stopped`.
- **Public models are SDK-owned and immutable.** Python: frozen,
  keyword-only dataclasses with tuples and timezone-aware datetimes; TS:
  readonly camelCase interfaces and model classes (`Image`, `Snapshot`) with
  readonly fields, frozen at run time along with list and search pages and
  their arrays (JSON fields such as `Volume.options` deep-frozen; live
  handles such as `Sandbox` are not). Sandbox metadata is read-only on the handle
  (reload with `refresh_data()` / `refreshData()`); constructors of the
  exported handle and service classes are internal (TS: the `INTERNAL`
  token from `src/v2/internal.ts`; Python: `_`-prefixed parameters), while
  Python's model dataclasses stay constructible. Their mapping fields
  (`Volume.options`, `Sandbox.labels`) are plain `dict` copies typed
  `Mapping`, never `MappingProxyType`, so `asdict` / `deepcopy` / `pickle` /
  `json.dumps` work. List and search pages are immutable (Python tuples, TS
  `readonly T[]`), keyword-only and not iterable in Python: `.items` is the
  one way in, in both SDKs. An absent value is `None` in Python and an
  optional `undefined` in TypeScript, never `null` (and never `''`, except the
  deprecated `region` of an image or a snapshot, which reads `''`, and its
  `available_in` / `availableIn` empty, when the API does not return them): a
  handle's `state` is always set (`unknown` before a read), and the `labels`
  of a create handle, or a fork handle whose detail read failed or was
  skipped (`wait_seconds=0`), are `None` / `undefined` (unknown, not empty)
  until a read reports them; `to_json()` / `toJSON()` write `labels`
  whenever they are known. The handle exposes the
  sandbox-scoped `access_token` / `accessToken` it authenticates with, but
  not its toolbox URL. `to_json()` / `toJSON()` return one
  credential- and URL-free camelCase `SandboxHandleJSON`, a snapshot only:
  reconnect with `get(sandboxId)`.
- **Ports own preview exposure.** Preview/public port verbs live under
  `sandbox.ports` in both SDKs.
- Python is **authored once, async**: every network-touching method is
  `async def` on the caller's loop, on classes named `Async*` (`AsyncDaytona`,
  `AsyncSandbox`, …). **`_sync/` is generated — never edit
  it (except `_sync/_runtime.py`).** Change the async class, run `python gen/gen_sync.py`, commit both;
  `tests/test_sync_surface.py` fails on drift and proves every public async
  method has a sync twin — the bare name (`AsyncSandbox` → `Sandbox`) —
  with identical parameters. Deadlines read
  `_clock.monotonic()` (tests patch that, not `time`, or they would also
  drive asyncio's scheduler). Sans-I/O `_core` carries the logic; keyword-only
  publics; no `Any` in public signatures. TS: options objects,
  no builder classes, no `any`/ts-ignore, discriminated unions for results.
- Tolerate unknown response fields everywhere.

## Dependency ranges

The SDKs are libraries: their dependency ranges are installed into the
user's application next to its other dependencies, so an unneeded floor
causes a resolver conflict there.

- **Floor = the oldest version CI tests.** The `python-lowest` job in
  `sdk-ci.yaml` installs every direct Python dependency at its floor
  (`uv pip install --resolution lowest-direct`); `typescript-lowest` does the
  same for the TypeScript runtime and peer dependencies
  (`sdk-typescript/scripts/dependency-floors.mjs`). Both run the suite. Lower a
  floor only together with a run that passes on it; raise one when the code
  starts needing a newer release (say why in the changelog fragment).
- **Transitive dependencies are not at their floors** in those jobs (Python
  resolves them to their newest; TypeScript keeps the lockfile's versions), so
  a transitive release the SDK breaks on is invisible there. When one is
  known, declare its floor directly with a comment saying why. If declaring it
  would cut off installs that work today, apply it only in the job instead
  (`sdk-python/lowest-constraints.txt`: httpx and httpcore on Python 3.14,
  where older releases fail to import). A marker line in `pyproject.toml` is
  not enough: uv, Poetry and PDM lock for every Python a project supports.
- **Security floors.** A direct dependency's floor never allows a release
  with a known advisory that the SDK's own use of it reaches (TypeScript
  `axios` and `ws`). Raising a Python floor stops installs pinned below it,
  so it waits for a release that may break; until then CI covers it with a
  skip, as for the httpcore 1.0.3 connection-release fix. Advisories in
  transitive dependencies are not floored.
  An advisory in a code path the SDK does not use is not a reason to raise a
  floor. The one deliberate exception is defense in depth on the TLS path:
  Python `anyio>=4.14.2` fixes a TLS host-name encoding advisory in
  the layer every async (and bridged sync) connection goes through, although
  httpx already encodes host names itself before they reach anyio.
  With `increase-if-necessary`, a Dependabot security update inside the
  range moves only the lockfile: raise the floor by hand in the same PR when
  this rule applies.
- **Ceiling = the next major.** Every runtime requirement is capped below the
  next major release, which may break the SDK before CI has run on it: Python
  `<N+1` (`pydantic<3`, `websockets<18`), below `1` for a 0.x project
  (`httpx<1`); TypeScript `^` ranges; Go needs none (a new major is a new
  module path). No caps on minors: new releases in range reach users at once,
  so `python-latest` runs the suite on them on every CI run and weekly, and
  the regular
  jobs get them through the weekly lockfile update.
  A new major arrives as its own Dependabot PR. For Python it moves only the
  ceiling (`websockets>=13,<19`). For npm it rewrites `^8.23.0` to `^9.0.0`,
  dropping the old major: edit it to `>=8.23.0 <10.0.0` (re-run `uv lock` or
  `npm install` after hand-editing a manifest). Merge once CI passes.
  The cost of ceilings: until that release, an application that needs the
  new major cannot install the current SDK, and its resolver may silently
  fall back to an older SDK release without the cap. So a release that
  moves a cap should follow a new major promptly.
- **Preferred versions come from the lockfiles** (`sdk-python/uv.lock`,
  `sdk-typescript/package-lock.json`): the regular CI jobs install from them
  (`uv sync --locked`, `npm ci`), as does local development outside the
  publish-time v0 bundle (bundling merges v0's dependencies into
  `package.json`, which then needs `npm install`), and Dependabot
  (`versioning-strategy: increase-if-necessary`) moves them to new releases
  without touching the manifest floors. Users' resolvers pick the newest
  version in range on their own.
- **Python versions:** where a floor has no wheels for a newer Python, add an
  environment-marker line for that Python (pydantic for 3.13 and 3.14) and a
  `python-lowest` matrix entry for it.
- **TypeScript:** at publish time `sdk-typescript/scripts/bundle-v0.mjs`
  rewrites the published manifest's `dependencies`: it starts from this
  package's own, then sets every package the bundled v0 code needs to the
  range in v0's root `package.json`, or to the version v0's `yarn.lock`
  resolves when that manifest does not declare it; an import with neither is
  left out and logged as "not declared" (Node built-ins and packages v0 gets
  transitively). The published floors and ceilings for shared packages
  (`axios`, `ws`) are therefore v0's, which can be higher than the floors
  `typescript-lowest` tests; a major update there reaches npm users only
  with a v0 pin that allows it.
- **Go:** `go.mod` has no separate lockfile; its requirements are the
  versions every consumer builds with at least (minimal version selection).
  On the 2.x line (`main`), Dependabot version updates for `sdk-go/` are off;
  raise a requirement only when the code needs it or for a security update.
  The `go` directive stays at the oldest Go release that is still supported.

## Shipped READMEs are public

`sdk-python/README.md` and `sdk-typescript/README.md` are packaged (PyPI `readme`,
npm `files`) and render on the registry pages. They are user-facing only:
install, quickstart, surface overview, errors, `DAYTONA_*` env vars. They must
not describe toolbox or proxy internals or wire shapes, ports, `/tmp` paths
or binaries. Contributor material (implementation notes, local verification)
lives in the unpackaged `sdk-python/DEVELOPMENT.md` / `sdk-typescript/DEVELOPMENT.md`.

## Verification

CI on the pull request is the gate: each workflow runs the suites below that
its path filters match. Locally, run only fast checks targeted at what you
changed (the tests, typecheck and lint for the touched files), plus any heavier
check you have reason to suspect, then push and let the PR run the rest. When a
CI check fails, reproduce that check locally, fix, and push again. The one
exception is patch coverage (below): no workflow gates it, so check it locally
for changes that add code.

Each package's full suite, for reference and for reproducing a CI failure:

```bash
(cd sdk-python && uv sync --locked --extra dev && .venv/bin/python -m pytest -x -q -n 8 -m "not timing" && .venv/bin/python -m pytest -x -q -m timing)
(cd sdk-typescript && npm install && npm run typecheck && npm test && npm run lint && npm run build)
(cd sdk-go && go build ./... && go vet ./... && go vet -tags e2e ./... && go test -race -shuffle=on -count=1 ./... && golangci-lint run ./...)
(cd cli && go vet ./... && go test ./...)
python3 scripts/changelog/assemble.py check --dir changelog.d
scripts/gen-contract-types.sh --check     # only after touching contract/ or a generator
```

TypeScript runtime compatibility (the packed package in Node, Bun, Deno,
bundlers, Next.js, Nuxt, Remix, workerd, Lambda, Azure Functions and a
browser, against a local mock API; CI workflow `TypeScript runtimes`):
`(cd sdk-typescript && npm run build && npm run test:runtime)`. Worth running
locally after touching the transports in `src/v2/http.ts`, the build, or `package.json`
`exports` / `imports`; see `sdk-typescript/runtime-tests/README.md`.

Optional, for larger changes: `.claude/skills/deep-review` is an adversarial,
local-only pre-review of a branch (never posted). It is not a required step;
run it when the user asks for it or when the change warrants it.

Patch coverage of a branch (target 60%; skill: `.claude/skills/coverage-preflight`):
generate the reports listed in `scripts/patch_coverage.py`, then
`python3 scripts/patch_coverage.py`.

Live suites, when credentials are available and the change alters behaviour
against the server: `DAYTONA_API_KEY=… ./e2e/run.sh` (Python and TypeScript;
`py` / `ts` for one). For Go: `DAYTONA_API_KEY=… ./e2e/run.sh go`.

### Rebasing a branch

- **Squash first if the branch is long.** Replaying many commits resolves the
  same conflicts (often in generated files) once per commit. PRs are
  squash-merged, so offer to squash the branch to one commit before rebasing;
  ask the user before rewriting their commits.
- **Regenerate, don't hand-merge, generated files**: `scripts/gen-contract-types.sh`
  for `contract/`, `python gen/gen_sync.py` in `sdk-python` for `_sync/`.
- **Clean rebase** (no conflicts, or conflicts only in generated files): push
  and wait for CI. No deep-review, coverage preflight or live e2e.
- **Rebase with hand-resolved conflicts**: run the targeted checks for the
  resolved files, push, and treat the push like any other fix in the loop
  below, since it changes hand-written code that cubic and Vidoc re-review.

## Pull requests

- The 2.x line lives on `main`: branch from it and target pull requests at it.
  The 0.x SDKs and CLI live on `release/v0`.
- Sign off every commit (`git commit -s`); sign the CLA once (the CLA check runs on every PR). See [CONTRIBUTING.md](CONTRIBUTING.md).
- E2E runs against the configured hosted deployment (production by default)
  and skips when its secrets are not available (pull requests from forks).
  **A PR that depends on API changes not yet deployed there fails e2e** (`py SDK E2E` /
  `ts SDK E2E`) until they ship — that is expected, not a bug to chase. Before
  debugging a red e2e, check whether the failing calls touch surface the PR
  adds or changes against the synced contract (`contract/`); if they do, say
  in the PR description which server change it waits for and move on.
  Maintainers coordinate deployments; contributors don't need to.
- Do not merge with failing checks.
- PRs are squash-merged. A squash message written for a maintainer ends its
  title with the PR number, `<type>(<scope>): <summary> (#N)`, and ends its
  body with a `Signed-off-by:` line for whoever merges it (the DCO covers the
  squash commit on `main` too). Pasting a custom title in GitHub's merge
  dialog replaces the `(#N)` it pre-fills, so the message has to carry it.
- `CI passed` is the check to require for test results: it waits for every
  other `pull_request` workflow that ran on the PR and fails if any of them did
  (E2E excluded; `.github/workflows/ci-passed.yaml`). A new CI workflow is
  counted automatically; add its name to `ci-passed-rerun.yaml` too.
- AX evals (`.github/workflows/ax_evals.yaml`) are informational and outside
  `CI passed`: a maintainer runs them with the `ax-eval` label or a manual
  dispatch, and a coding agent tries real tasks with the SDK or CLI built from
  the PR. A red row is a finding about agent experience, not a failed check;
  the harness and prompts (`scripts/ax-evals/`) take effect from `main`.

### After opening a PR — iterate until it is clean

cubic (`cubic-dev-ai`) and Vidoc (`vidoc-agent`) review every PR. An agent
that opens a PR keeps working it, fix → push → re-check, until all three of
these hold, and only then reports it as ready (after a clean rebase, see
above, only CI needs re-checking):

1. **cubic** — run the `.claude/skills/cubic-loop` skill in **PR mode** until
   no unresolved cubic threads remain (P3-only counts as clean). A won't-fix
   gets a reply with the reasoning and is then resolved.
2. **Vidoc** — its `Vidoc security review` comment (marker
   `vidoc:scan-result`) on the latest push reports no issues, or every finding
   is fixed or answered with a reply explaining why it does not apply. A
   `Partial review` that left changed files unanalyzed is not clean: say so in
   the PR instead of counting it. A push triggers a new scan; read the latest
   one.
3. **CI** — `CI passed` is green, and every other failing check is fixed or
   explained. The only failure that may stay red is e2e waiting on an
   undeployed API change (see above), recorded in the PR description.

If a round makes no progress, or a finding needs a judgement call, stop and
report what remains and why instead of looping.

## Architecture decision records — `docs/adr/`

Decisions about the SDK and CLI surface that outlive a PR (the parity rules,
versioning, the v0 → v2 migration, …) are recorded as
`docs/adr/NNNN-<title>.md` with a `Status:` line (`proposed`, `accepted`,
`implemented`, `superseded by NNNN`). Write them for an outside reader and
cover only SDK and CLI behavior. A PR that changes a recorded decision
updates its record.

## Licensing

`cli/` is AGPL-3.0 (`cli/LICENSE`); everything else is Apache-2.0 (`LICENSE`,
`COPYRIGHT`, `NOTICE`). Every handwritten source file starts with its SPDX
header — `Copyright Daytona Platforms Inc.` plus `SPDX-License-Identifier:
AGPL-3.0` under `cli/`, `Apache-2.0` elsewhere — and the `License headers`
check enforces it (`.licenserc.yaml`). Add the header to every new file, or
run `license-eye -c .licenserc.yaml header fix`. Generated files are exempt
(they say so in their first line), except the synchronous Python surface,
whose generator (`sdk-python/gen/gen_sync.py`) emits the header itself.
Contributions need a DCO sign-off on every commit and a one-time CLA
signature ([CONTRIBUTING.md](CONTRIBUTING.md)).

## Releases

[RELEASING.md](docs/RELEASING.md) · [VERSIONING.md](docs/VERSIONING.md) ·
[CHANGELOG.md](CHANGELOG.md).
