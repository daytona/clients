# @daytona/sdk

The official TypeScript SDK for Daytona sandboxes. Ships ESM + CJS with type
declarations. Node >= 22.15 (or a browser environment with `WebSocket`).

## Install

```bash
npm install @daytona/sdk
```

This installs the latest stable 2.x release (the `latest` dist-tag).
A pre-release is published under its own dist-tag, `next` for a release
candidate and `alpha` for an alpha; a dist-tag exists only once such a
release has been published, and it can point at a release older than the
current stable one. To try a pre-release, pin its exact `X.Y.Z-rc.N` /
`X.Y.Z-alpha.N` version (`npm view @daytona/sdk dist-tags` lists the current
tags).

The legacy package `@daytonaio/sdk` is published only from the 0.x line:
installing or upgrading it never gives you 2.x. Install `@daytona/sdk`.

The package includes the v0 namespace, so installing it also installs the
0.x SDK's runtime dependencies (AWS S3 client, OpenTelemetry, socket.io, …),
even if you only use `daytona.v2`. In Node builds they load only on first
`daytona.v0` access (a browser bundle of the root includes them; see Browser apps).

Tracing is off unless you set `otelEnabled`. The published package already
includes `@opentelemetry/api`; install it yourself only for an unbundled build
from source.

Type-checking the root `@daytona/sdk` declarations with `skipLibCheck: false`
needs TypeScript 5.7 or later (and `esModuleInterop` under node10 / CommonJS
resolution, as for the 0.x SDK): the root's `daytona.v0` type comes from the
vendored v0 SDK, whose declarations use generic `Uint8Array<…>` and a default
import of `isomorphic-ws`. A Node-only project does not need the `dom` lib:
`@types/node` declares the web types the declarations use from 20.16.3 on
the 20.x line and from 22.5.2 on the 22.x line (every 24.x release works).

## Quickstart

```ts
import { Daytona } from '@daytona/sdk'

const daytona = new Daytona({
  apiKey: 'dtn_...', // a project API key, minted in the dashboard
  requestTimeoutSeconds: 30, // total time per ordinary request (default 60)
  // jwtToken: 'eyJ...',   // optional alternative to apiKey
  // projectId: '00000000-0000-0000-0000-000000000000',
  // organizationId: 'org-id', // v0 only
  // target: 'eu', // deprecated, v0 only: pass `target` per d.v0 create instead
  // otelEnabled: true,
  // otelPackagesDir: import.meta.dirname, // v0 only: where d.v0 also loads OpenTelemetry from (`__dirname` in CommonJS)
  // connectionPoolMaxsize: 32,
})

await daytona.v2.images.pull('python:3.12', { name: 'py312' }) // waits until ready
const sandbox = await daytona.v2.create('py312', { waitSeconds: 60 })
// create() returns the handle even if its wait ended before the sandbox started
if (sandbox.state !== 'started') await sandbox.wait()
const result = await sandbox.exec('python -V')
console.log(result.exitCode, result.output)
await daytona.v2.delete(sandbox)
```

`images.pull()` waits until ready by default. Set `{ wait: false }` to skip
the readiness wait, or `{ timeoutSeconds: 120 }` for a 120-second budget
(omitted, `0` or a value above about 24.8 days is unbounded). A failed import throws
`ImageBuildFailedError` with the server's error message. `images.build()`
remains non-waiting.

Image names may not start with a resource id prefix (`img_`, `snap_`, `sbx_`,
`vol_`, `fn_`): such a name throws `ImageNameReservedError`. A named
`images.pull()` whose name already exists for different content or import
options (source, builder region, CPU architecture) throws `ImageNameTakenError` (409
`IMAGE_NAME_TAKEN`) and changes nothing; an identical one returns the existing
image (a failed one is imported again). Capturing or promoting to a name that
exists throws `ImageNameTakenError` too.

A request that would start a new Dockerfile build (`images.build()`,
`images.buildFromContext()`, `createFromBuild()`) throws `OrgSuspendedError`
for a suspended organization and `ProjectBudgetExceededError` for a project at
its monthly budget. A registry import (`images.pull()`, or a bare
`ImageBuilder.fromRegistry(...)` with no further steps) starts no build and is
not refused.

The root client is the only way to build a client: `daytona.v2` and
`daytona.v0` are its namespace clients. `@daytona/sdk/v2` exports v2's resource
types, builders and errors, but not a client (`import { Daytona } from
'@daytona/sdk/v2'` fails); type a stored v2 client as `DaytonaV2Client` from
`@daytona/sdk`.

`daytona.v2` waits (`create`, `start`, `wait`, …) ride one WebSocket
per regional API endpoint, shared by the v2 clients in the process with matching connection settings
(API URL, API key or JWT identity, request timeout and response body cap) and
events settings (`sharedHub` and `events` on the config). Closing is optional: in Node an idle socket stays open
for the next wait but does not keep the process alive, so a script can simply
end; a runtime where the socket cannot be released from the event loop closes
it 10 s after the last wait instead, and `events.idleCloseSeconds` overrides
either (values above about 24 days clamp to that maximum). `await daytona.close()`
releases this client's reference at once; the shared socket closes when the
last client sharing it closes.
New requests on a stored v2 client or any of its handles after closing throw
`ClientClosedError` (`CLIENT_CLOSED`, source `SDK`, no HTTP status).
Accessing `root.v2` after `await root.close()` builds a fresh working client.
Error constructors that take `ErrorOptions` reject unknown option keys and a
`statusCode` that is not an integer number (or `undefined`) with `TypeError`.
A non-Cloud `DAYTONA_API_URL` emits a warning once per process: SDK 2.x ignores
this legacy variable. Use SDK 0.x for a custom API URL.

The root client reads `DAYTONA_API_KEY`, `DAYTONA_JWT_TOKEN`,
`DAYTONA_ORGANIZATION_ID` (scopes a JWT for the v0 namespace),
`DAYTONA_PROJECT_ID` (scopes a JWT for the v2 namespace), and
`DAYTONA_OTEL_ENABLED` from the environment when a field is omitted.
The 2.x client trims environment values of whitespace and a leading or
trailing byte order mark (`d.v0` reads them as the 0.x SDK does), and a blank
one counts as unset; values you
pass in the config are used as given, and an empty one (`apiKey: ''`, …)
throws `BadRequestError` instead of falling back to the environment. The API
key or JWT is the exception to "as given": surrounding spaces, tabs and line
breaks are trimmed from it too, so a key read from a file with a trailing
newline is sent without it. A key or JWT you pass that is blank after trimming,
or one from either source that contains a character other than printable
ASCII, makes `daytona.v2` throw `BadRequestError` before any request; the
message never contains the value. `daytona.v0` keeps the 0.x SDK's own handling of the credential.
`DAYTONA_V2_API_URL` selects another v2 API endpoint (a regional endpoint, as
`daytona region list` in the CLI shows them, or a test environment);
when it is unset the SDK uses its built-in default API URL. `daytona.v0`
always targets Daytona's v0 API URL. SDK 2.x never routes using `DAYTONA_API_URL`, the
0.x SDK's variable.
`daytona.v2` reads `DAYTONA_*` variables from the process environment only;
`daytona.v0` keeps the 0.x SDK's behaviour of also reading `.env.local` /
`.env` when `dotenv` is installed. Export the key, or pass `apiKey`, so both
namespaces see it.

`new Daytona(config)` copies the config: changing the object afterwards has no
effect on the client. A key the config does not define throws
`BadRequestError`, and a renamed key names its replacement (`requestTimeout`
→ `requestTimeoutSeconds`; `events.reconcileIntervalMs` /
`events.idleCloseMs` → `reconcileIntervalSeconds` / `idleCloseSeconds`).
`requestTimeoutSeconds` (default 60; `0`, or a value above 2,147,483.647 (about 24.8 days),
means no limit) is the total time one
ordinary request may take before it throws `ClientTimeoutError`; waits and long
polls use their own budget, streams are bounded only until their response
arrives, and file transfers have no total limit but throw `ClientTimeoutError`
once no bytes move for that long (with `requestTimeoutSeconds: 0` they are not
bounded at all). `maxResponseBytes` (an integer; `undefined` or `null` keep the
1 GiB default, `0` means no limit, and any other value is a `BadRequestError`) caps every response body the SDK holds in memory whole: a larger
body throws `PayloadTooLargeError` before it is read in full (an error response
keeps its status's error).

The root package exports a shared v0/v2 error hierarchy (`DaytonaError`,
`DaytonaNotFoundError`, `DaytonaTimeoutError`, …). Catch those from
`@daytona/sdk` when code may see either namespace, including v0 error classes
imported from `@daytona/sdk/v0`; v2-only errors stay on `@daytona/sdk/v2`.

`@daytona/sdk/v0` is the 0.x Daytona SDK, vendored into this package at a
pinned release. It exports the 0.x resource types and errors, but not the
client: the root client is the only way to build one (`new Daytona().v0`).
`import { Daytona } from '@daytona/sdk/v0'` is a type error in TypeScript, and
in Node.js an ES module import of it fails when the module loads. Where the
CommonJS build exposes it (`require('@daytona/sdk/v0').Daytona`, and imports in
runtimes such as Bun or Deno that see every CommonJS export), `Daytona` is a
stub that throws an error naming the root form when it is called or
constructed. Type
a stored v0 client as `DaytonaV0Client` from `@daytona/sdk`.

Need the 0.x SDK side-by-side while you migrate? Keep your existing type
imports on `@daytona/sdk/v0`, move new code to `@daytona/sdk/v2`, and use the
root client for shared credentials:

```ts
import { Daytona } from '@daytona/sdk'

const daytona = new Daytona({ apiKey: 'dtn_...' })
for await (const sandbox of daytona.v0.list()) console.log(sandbox.id)
await daytona.v2.images.pull('python:3.12', { name: 'py312' })
await daytona.v2.create('py312')
```

`daytona.v2.create()` with no image (or `create(options)`) boots the platform
default image, where the deployment configures one.
`daytona.v2.images.list({ platform: 'true' })` lists the platform images; the
default one, if any, has `default: true`. When no default is configured, the
create throws `DEFAULT_IMAGE_NOT_CONFIGURED` (400): register an image and
create from it instead, `await daytona.v2.images.pull('python:3.12', { name:
'py312' })` then `await daytona.v2.create('py312')`.

SDK 2.x targets Daytona Cloud. For a custom API URL, stay on SDK 0.x: the root
rejects `apiUrl`, and SDK 2.x (`daytona.v0` included) never routes with
`DAYTONA_API_URL` (a non-Cloud value only gets a one-time warning).

`daytona.v0` is the v0 SDK's own `Daytona` client, the same instance on every
access, so code written against the v0 SDK keeps its types, `instanceof`
checks and service references. In Node builds the first access loads the v0 SDK
synchronously (about 100 ms, once per process; an app that cares can touch
`daytona.v0` once at startup), and code that only uses `daytona.v2` never loads it.

**Browser apps:** `daytona.v0` works in browsers too. A browser bundle of the
root client includes the v0 SDK (the bundler resolves it at build time, so
`daytona.v0` stays synchronous), which makes the root heavier for browser
apps: about 850 kB minified with webpack, against about 64 kB for v2 alone.
Browser apps pay it even when they only use v2, because the root is the only
way to build a client. Node builds are unaffected:
they load the v0 SDK only on the first `daytona.v0` access. v0 operations that
use Node APIs (file transfers, `Image.addLocalDir`) need the same bundler
setup the 0.x SDK needed in a browser (Node polyfills such as
`vite-plugin-node-polyfills` for `Buffer`, `process` and `global`).

**Other runtimes:**

- **Deno** needs `--allow-env` without a list of names: a dependency reads the
  whole environment when the package loads, so `--allow-env=DAYTONA_API_KEY`
  fails with `NotCapable`. Add `--allow-net` for the API and sandbox hosts
  (and `--allow-read` when the package comes from a local `node_modules`).
- **Bun** cannot release the waits' WebSocket from its event loop, so after
  the last wait the process stays alive until the socket's idle close (10 s by
  default). `await daytona.close()` when you are done to exit at once.
- **A Node.js ES module bundle** (esbuild `--platform=node --format=esm`)
  needs a `require` for the CommonJS dependencies it inlines; without one it
  fails at startup with `Dynamic require of "util" is not supported`. Add
  this banner: `--banner:js="import { createRequire } from 'node:module'; const
  require = createRequire(import.meta.url);"`. A CommonJS bundle
  (`--format=cjs`) needs nothing.

Exactly one of `apiKey` or `jwtToken` must be configured. `jwtToken` requires
`projectId`; the SDK exchanges that OIDC JWT lazily for a short-lived,
project-scoped platform token and reuses it for every request it makes.
Per-sandbox `accessToken` overrides are unchanged.

`connectionPoolMaxsize` is Node-only and sets keep-alive `http.Agent` /
`https.Agent` socket pool sizes for axios-backed SDK requests.

`otelEnabled` is opt-in. When enabled, each SDK HTTP request runs inside a
client span and injects W3C trace headers. The SDK does not install a tracer
provider or exporter; your application owns that setup. In Node the SDK loads
the optional `@opentelemetry/api` peer itself; in a bundled browser app pass
your own module so the bundler can resolve it:

```ts
import * as otel from '@opentelemetry/api'
const daytona = new Daytona({ otelEnabled: true, otelApi: otel })
```

With `otelEnabled`, `daytona.v0` (the 0.x client) loads the OpenTelemetry
SDK at run time: from where `@daytona/sdk` is installed, then from
`otelPackagesDir` when you set it, then from your app's entry script (the file
passed to `node`: its directory's `node_modules` and those of its parents),
never from the working directory on its own. A bundle started directly with
`node /path/to/bundle.js` therefore finds packages installed next to it or in a
parent directory, whatever directory the process starts in. Set
`otelPackagesDir` to an absolute directory whose `node_modules` (or a parent's)
holds those packages when your bundle does not keep the SDK's location and is
started by a launcher whose own entry script lives elsewhere, for example a
function runtime or a process manager. It is read only from this object; a relative path is refused when
`daytona.v0` is first used.

```ts
const daytona = new Daytona({
  otelEnabled: true,
  // The directory whose node_modules holds the OpenTelemetry packages (here: next to the bundle).
  otelPackagesDir: import.meta.dirname, // `__dirname` in a CommonJS bundle
})
```

### Regions and safe create retries

Set `DAYTONA_V2_API_URL` only when you need a non-default v2 API endpoint. `region` on each `create*()` chooses an ID listed by `daytona region list`.
The response identifies the default region and lists region names,
availability, and published API URLs. Omit `region` to use the default.
Commands and files target the selected sandbox. When you select a regional
API endpoint, use resources available through that endpoint.

To run an image build or import in a chosen region, name it on the builder.
`images.build()`, `images.buildFromContext()` and `images.pull()` take it as
`builderSandbox`; `createFromBuild()` uses its own `region` for both the
builder and the sandbox:

```ts
await daytona.v2.images.pull('python:3.12', { name: 'py312', builderSandbox: { region: '<region>' } })
```

`region` on those three `images` methods is deprecated: it works as before and
warns once per process; two different regions throw `BadRequestError`. The
`region` and `availableIn` of an `Image` or a `Snapshot` are deprecated too,
because the Daytona API will stop returning them; they read as `''` and `[]`
when it does not. To choose where a sandbox runs, set the region when you
create it. If you chose a region when you made the image or snapshot, keep
that value and use it.

A region that is not currently available for creates throws
`REGION_UNAVAILABLE` (409). Some regions are groups of others (a geo area, or
`earth`): a sandbox create may name one and lands in a region inside it, but
image creates need a region that is not a group, and the API rejects a group
with 400. The SDKs do not list regions or CPU types: use the CLI
(`daytona region list`, `daytona cpu-type list --region <region>`).

Every `create*()` sends an idempotency key: the one you pass as
`idempotencyKey` (printable ASCII with no leading or trailing space, at most
256 bytes), else one derived from `name` (next section), else a random UUID
per invocation. If the create request times out or loses its connection,
`SandboxCreateRequestTimeoutError` / `SandboxCreateConnectionError` exposes
`idempotencyKey`. Retry with that key and **the identical create options**; do
not start a fresh-key create to recover a lost response. A changed request
under the same key is a 409, never a silent replay of the original options.
Keys are scoped to the project and the API endpoint that served the
create, not checked across regions; changing regions requires a
new operation and key. Deleting a sandbox releases its key when deletion is
requested, so the same key (or the same name) creates a fresh sandbox afterwards.

### Names, get-or-create and `findByName()`

Sandbox names are **not unique** display metadata. Passing `name` to any
`create*()` also gives it permanent **get-or-create** behavior: repeating
`create('py312', { name: 'example-user' })` with the same options returns the
same sandbox. Its `accessToken` is returned only on the first call. A blank
name is rejected before any request: omit `name` for a generated one.
A failed sandbox is retained by this named get-or-create behavior until
deleted: retrying the same request (same options) at the same regional API
endpoint does not replace it. Changed options give 409; an explicit
`idempotencyKey` wins over the name-derived key. A failed create's
`SandboxTerminalStateError.sandboxId` lets you retrieve or delete it.

The SDK supplies a stable idempotency key derived from the name unless you
pass `idempotencyKey`. Python and TypeScript use the same derivation. The
name is also available as `labels.name`; a conflicting explicit `labels.name`
is rejected. The get-or-create rules are:

- **Region-scoped.** Creates through different regional API endpoints can
  return different sandboxes; use the same region and endpoint for a given
  end user's retries.
- **Exact.** `create('py312', { name: 'example-user', resources: { cpu: 2 } })` followed by
  `create('py312', { name: 'example-user', resources: { cpu: 8 } })` is a 409, not a silent replay of
  the 2-CPU sandbox. Change the options and you need a new name or an explicit
  key.
- **Released on delete.** Delete the sandbox and `create(…, { name: 'example-user' })`
  makes a new one.

`findByName(name, { region })` returns **all** sandboxes carrying that exact
`name` label, newest first, as an array (names are not unique);
`destroyed`/`destroying` ones are left out. This is the explicit exception to
the SDK's one-page pagination rule. A named `region` returns only the
sandboxes in that region (the region a create with that `region` lands in);
omitting it, or `'local'`, searches every region. A new sandbox becomes searchable shortly after its create, so a lookup right after a
create can miss it — the get-or-create below stays safe, because the repeat
create derives the same key and returns the same sandbox. A deployment
without search raises `SearchNotConfiguredError` (501). Together:

```ts
const [existing] = await daytona.v2.findByName('example-user')
const sandbox = existing ?? (await daytona.v2.create('py312', { name: 'example-user' }))
// Two callers racing on an empty result still get ONE sandbox: both creates
// use the same name and options.
```

## What you get

### Follow build logs

`images.build()` returns the submitted `Image` without waiting for the build.
Follow its output with `images.followBuildLogs(image.id, { onLogs })`, or just
wait for the result with `images.get(image.id, { wait: 'ready', timeoutSeconds })`:

These two snippets target **Node.js** (`process.stdout`). In a browser, replace
`onLogs` with a callback that appends each chunk to your UI. For a CLI that handles
slow pipes and early reader closure, use the `follow-build-logs` SDK example.

```ts
import { BuildLogInterruptedError, ImageBuilder } from '@daytona/sdk/v2'

const image = await daytona.v2.images.build(
  ImageBuilder.fromRegistry('python:3.12').runCommands('python -V'),
  { name: 'my-worker' },
)
const controller = new AbortController()
try {
  const result = await daytona.v2.images.followBuildLogs(image.id, {
    onLogs: chunk => { process.stdout.write(chunk) },
    timeoutSeconds: 600, // zero/omitted adds no observation deadline
    signal: controller.signal,
  })
  console.log(result.status, result.reason, result.outputComplete)
} catch (error) {
  if (!(error instanceof BuildLogInterruptedError)) throw error
  console.error('Observation interrupted; last checkpoint:', error.cursor)
}

// For an existing sandbox's build:
await (await daytona.v2.get('sandbox-id')).followBuildLogs({
  onLogs: chunk => { process.stdout.write(chunk) },
})
```

`onLogs` is required. Optional `onEvent` receives a discriminated `BuildLogEvent`
union (`event.type` selects the variant), including states, gaps and source
unavailability. Without it, each of these diagnostics reaches `onLogs` as one
`[build logs: <type>]` line carrying the event's fields, the same line in the
Python SDK; it is meant for reading, so pass `onEvent` to handle the events in
code. An image can be followed by its id or its name, except an image named
`search` (the name of the search route), which is followed by its id. Both
callbacks may return promises and are awaited before checkpointing. Build failure is a result, not a connection error. An event
kind a later API adds is skipped (it does not move the cursor). An HTTP error of
the first request, such as `NotFoundError` for an unknown image, is thrown as
that typed error rather than as `BuildLogInterruptedError`.
`outputComplete` describes the requested cursor-to-end interval; gaps keep it
false even after reconnection. `sandbox.buildLogs()` remains a one-shot string
of currently retained output.
One-shot reads reject responses exceeding 2 MiB of received body bytes with
`BUILD_LOG_PROTOCOL_ERROR`, rather than silently truncating them.

A deadline in a state event is server execution metadata, not a client abort:
the follower still drains final output and waits for `done` with reason
`deadline`. Your `timeoutSeconds` and `signal` remain independent observation limits.
`requestTimeoutSeconds` bounds discovery, one-shot reads, and error-response
bodies, including after headers arrive; it does not limit a healthy live log
stream.

Pass `cursor` to resume a saved checkpoint. Automatic reconnects preserve
partial UTF-8 characters; a fresh follower starting mid-character can emit a
replacement character. Persist consumed output and its event cursor together
if you need application-level restart safety. Callback exceptions stop without
retry, since their side effects may already have happened. A timeout or abort
closes the observation, not the build. Source changes never restart from zero
automatically. Unavailable output is reported as an `unavailable` event;
queued builds continue to be observed until completion or a deadline.
Cancellation stops awaiting a pending callback but cannot undo its side effects;
make asynchronous callback work cancellation-aware when needed.

### Image build history

Each build is one run of an image's Dockerfile on a dedicated builder. An
image reports its newest build as `image.lastBuild` (absent for an image that
was not built from a Dockerfile, such as a registry import or a platform
image), and `images.listBuilds(image)` returns one page of its builds, newest
first, by the image's id or name; `images.iterBuilds(image)` walks every page:

```ts
for await (const build of daytona.v2.images.iterBuilds('my-worker')) {
  console.log(build.id, build.status, build.cause, build.durationSeconds, build.error)
}
```

`status` is `running`, `succeeded` or `failed`. A failed build's `cause` says
who caused it: `build_command`, `build_deadline` or `image_too_large` (the
Dockerfile or the image size), or `platform`; a build that failed because of
the platform is not charged (`billable` is `false`). `chargeStatus` says where
the build's charge stands. A value a later API adds reads `'unknown'`, with the
API's value on `rawStatus`, `rawCause` or `rawChargeStatus`. Where the
API serves image search, `images.list()` reads `lastBuild` from the search
index, so it can briefly lag a build that just started or ended; elsewhere
`images.list()` and `images.get()` read it at once. A value that is one image's
id and another image's name is ambiguous: `listBuilds` and `iterBuilds` throw
`BadRequestError` (400, `BAD_REQUEST`), so pass the id.

### Surface overview

- **`daytona.v2` client** — sandbox lifecycle (`create`, `get`, `list`, `iter`,
  `start`, `stop`, `pause`, `resume`, `restart`, `delete`) plus platform
  services: `images`, `snapshots`, `volumes`, `secrets`, `registries`,
  `reservations`, `macModels`.
- **Bucket volumes** — to mount an S3 bucket you own, create a bucket volume
  for it with `volumes.create({ name, bucket: { name: 'corp-data',
  accessKeySecret: 'AWS_KEY', secretKeySecret: 'AWS_SECRET' } })` (two project
  secrets holding the bucket's keys) or, for an AWS bucket, `bucket: { name,
  roleArn }` (an IAM role the platform assumes), then attach it when creating
  a sandbox through the `volumes` option. `bucket` also takes `endpoint`,
  `region`, `prefix` and `pathStyle`; a role ARN with the secret names, one
  secret name alone, or `sizeGib` with a bucket throws `BadRequestError`
  before any request. The dashboard and `daytona volume create NAME --type
  bucket --bucket BUCKET_NAME --access-key-secret ACCESS_KEY_SECRET
  --secret-key-secret SECRET_KEY_SECRET` (both values name project secrets;
  `--role-arn ROLE_ARN` replaces the two for an AWS bucket) create the same
  volume.
- **Registry credentials** — `registries.set(host, { username, kind,
  password, description })` stores a private registry's credentials for image
  pulls and builds; `list()`, `iter()` and `get(host)` return metadata only,
  and `delete(host)` removes one. Passwords are write-only and never returned.
  `set()` replaces the whole credential in one request, so it takes everything
  each time: `kind` is required (`basic`, `ghcr`, `gcr`, `ecr`, or `ecr_role`,
  whose username is an IAM role ARN and which needs no password), and an
  omitted `description` leaves the credential without one. Daytona Cloud does
  not serve the single-credential read yet: until it does, `get(host)` throws
  `NotFoundError` even for a credential that exists, so find one with
  `list()` or `iter()` instead.
- **Sandbox search** — `list({ cursor, limit })` returns one page without
  filters; `iter({ cursor, limit })` traverses those pages. Where the
  deployment serves search, lists (sandboxes, images and snapshots) read it
  and are eventually consistent: an item just created may be
  missing, and `get()` reads it at once. They fall back to the plain list routes only
  where search is not served (`501 SEARCH_NOT_CONFIGURED`, or `404` from an
  older API); a `503 SEARCH_UNAVAILABLE` is raised, never a fallback. Use `search()` for
  eventually consistent, all-region filtering by `states`, `sandboxClass`,
  `region`, `labels`, `persistent`, resource/timestamp bounds, `sort`, `order`, and other
  search options. An omitted option (or JavaScript `null`) selects everything; an empty `states`,
  `sandboxClass` or `region` array, or empty `labels`, is a `BadRequestError`.
  `states` accepts a public state or array, for example
  `{ states: ['started', 'paused'] }`; `unknown` is not searchable.
  `persistent: true` selects persistent sandboxes; `false` selects ephemeral
  sandboxes, and omitting it (or JavaScript `null`) leaves both kinds.
  `region` takes region IDs; a region that contains other regions (a geo
  group, or `earth`) matches every region inside it, and an unknown region is
  a `BadRequestError`. Timestamp filters are half-open:
  `createdStartAt` / `createdEndAt`, `updatedStartAt` / `updatedEndAt`, and
  `lastActivityStartAt` / `lastActivityEndAt`; each start is inclusive and
  each end is exclusive. The query text `q` is matched word by word: a
  sandbox matches when any word of `q` is a word of its name or image
  reference (whole words, no prefix matching: use `namePrefix` /
  `imageRefPrefix`), and a `q` shaped like a sandbox id also matches that
  sandbox. Results come in `sort` / `order` order (creation time, newest
  first, by default), not by relevance. Search, and `findByName()` with it, can lag a create,
  delete or label change by a few seconds: a sandbox just deleted can still
  appear, and one just labelled can still miss a label filter.
  `searchIter(options)` takes the same options and walks every page of the
  result (`limit` is the page size), with `iter()`'s page retry and
  `pageCursor` resume.
- **Network policy** (Linux, macOS and Windows sandboxes; the API rejects
  unsupported sandbox configurations) — create-time `networkPolicy` on
  `create`, `createFromBuild`, `createMacos` and `createWindows` (a full-snapshot restore and `sandbox.fork()` inherit the
  source sandbox's policy), plus
  `sandbox.getNetworkPolicy()`, `sandbox.updateNetworkPolicy(networkPolicy, { ifMatch })`, and
  `sandbox.resetNetworkPolicy({ ifMatch })` over `GET|PUT /sandboxes/{id}/network-policy`.
  Responses expose desired vs applied policy, the latest quoted ETag, pending
  or failed apply state, and the `appliedStartId` of the sandbox start that
  received the active policy. Writes are full
  replacement only; reset is an explicit JSON `null`; the SDK does not auto-GET
  or auto-retry around stale `If-Match`. Pass `ifMatch` exactly as the last
  read or update returned its `etag` (an opaque, quoted string): a stale one
  throws `PreconditionFailedError` (412). The SDK refuses an empty `ifMatch`,
  or one that is not printable ASCII or has leading or trailing spaces, with
  `BadRequestError` (400) before sending; the API answers 400 for some other
  malformed values (`'"bogus"'`, for one). Domain allow-lists imply default-deny:
  omitting `blockAll` while setting `allowDomains` lets the API normalize it to
  `true`, while an explicit `blockAll: false` is rejected locally with
  `NETWORK_POLICY_DOMAINS_REQUIRE_BLOCK_ALL`. A non-empty `allowCidrs` needs
  `blockAll: true` or `allowDomains`: without them the policy is open and
  ignores `allowCidrs`, so the SDK refuses it locally. `blockAll: true` with
  `allowCidrs` and no `allowDomains` is the CIDR-only mode, which is **not a
  DNS exfiltration boundary**: DNS A lookups can include any name, but only
  answers inside `allowCidrs` come back, so a sandbox can
  carry data out in the names it looks up. When lookups must be contained, set
  `allowDomains` — `allowDomains: []` resolves no tenant name (a domain list,
  even an empty one, also denies TCP 80/443 to `allowCidrs` unless the name is
  listed). Without transparent TCP, `blockAll: true` with no allow list
  refuses every lookup except platform-reserved names.
  `outboundProxy: { url, credentialsSecret }`
  (`OutboundProxyInput`) sends the sandbox's web egress through an HTTP or
  HTTPS forward proxy on create and on `updateNetworkPolicy`;
  `credentialsSecret` names a project secret holding `username:password`
  (sent to the proxy, never into the sandbox) and needs an `https` URL, which
  the SDK checks before sending; an empty one means no credentials. The
  secret's `allowedDomains` must include the proxy host (`['*']` for an IP
  address host), or the API refuses it.
  On macOS, `outboundProxy: { url, transparentTcp: true }` sends all outbound
  TCP through the proxy, including SSH and database connections. DNS lookups
  return stand-in addresses; the proxy resolves the names. Other traffic,
  including UDP, is blocked. Port 80 accepts only HTTP and port 443 only TLS
  with a server name, so SSH on port 443 closes. Enabling transparent TCP
  ends open connections. Omit `blockAll` (it defaults to `true` in this mode)
  or set it to `true`, and omit `allowDomains`, `allowCidrs` and
  `passthroughDomains`. Use an existing reservation where
  `reservation.software?.features.includes('outbound_proxy_transparent_tcp')`
  is true. You cannot use `'new'`, auto-reserve or volumes. These limits also
  apply to copies of disks that received stand-in addresses, even after opting out.
  An update replaces the whole policy. Sending only a web proxy drops
  `blockAll` and any allow lists. Omitting `transparentTcp` turns it off
  even if you keep the web proxy. **Keep `blockAll: true` when opting
  out** or traffic such as SSH can go directly to its destination. Omitting
  `outboundProxy` (or setting it to `null`) removes the proxy.
  The policy reads it back as `outboundProxy`
  (`OutboundProxy`, with the normalized URL; absent when egress is not
  proxied). The proxy works on Linux and macOS where support is enabled. If
  removal on macOS throws `ConflictError` with code
  `MACOS_OUTBOUND_PROXY_REMOVAL_REQUIRES_STOP`, stop a persistent sandbox,
  read its current policy and ETag, then retry the removal. An ephemeral
  sandbox cannot stop; create a replacement without the proxy. Adding a proxy
  throws `BadRequestError` (400) when macOS proxy support is disabled, or
  `ServiceUnavailableError` (503) when the outbound proxy feature is disabled.
  `passthroughDomains` lists entries of `allowDomains` whose HTTPS
  connections on TCP port 443 are relayed without TLS termination: HTTP on them is not
  inspected and secrets are never substituted on them. Passthrough routes by
  the TLS server name alone, so a destination that shares a TLS endpoint with
  other hosts can be used for domain fronting: treat an entry as an allowance
  for that server name, not an HTTP host restriction. Omitted or empty
  terminates every allowed domain. The API refuses an entry that is not in
  `allowDomains` or that overlaps an attached secret's allowed domains, and
  answers 503 where no capacity in the region supports it yet. The policy
  reads them back as `passthroughDomains` (empty when none).
  Unsupported sandbox configurations return `UNSUPPORTED_OPERATION`.
- **Runtime-managed sandbox secrets** (supported Linux sandbox configurations)
  — `sandbox.getSecrets()` and `sandbox.replaceSecrets([...], { ifMatch })` over
  `GET|PUT /sandboxes/{id}/secrets`.
  Responses expose desired secret names, desired/applied revisions, the quoted
  ETag, the apply `status` (`pending`/`applied`/`failed`) with its `error`, and
  capture metadata. `SandboxSecretsInfo.bindings` lists each attached secret
  with the environment variable it is injected under, as a readonly array of
  `SandboxSecretBinding` (a type exported from `@daytona/sdk/v2`, with `name` and
  `env`), in the order of `secrets`; it is empty when none is reported, which is
  also what an API that does not report bindings gives. Writes are full replacement only,
  use caller-supplied `If-Match` (the same ETag rules and errors as the network
  policy), and never send or return secret values. Replacement takes names
  or `{ name, env }` attachments, and so does the `secrets` option of
  image and build creates, which macOS creates accept too (a snapshot restore
  takes none; only the runtime reads and replacement above are Linux-only). An `env` alias other than the
  secret's name needs server support for aliases.
- **`Sandbox`** — a serializable handle with `fork()`, `wait()` and
  the `process`, `fs`, `git`, `interpreter`, `pty`, `ports`, `volumes`,
  `docker`, `mcp` and `computerUse` namespaces. Sandbox handles do not need explicit
  disposal. `autoDelete` defaults to `false`; pass `autoDelete: true` to a
  create, `get()` or `fork()` call to delete the sandbox on `await using` scope exit
  (explicit resource management: Node 24+, or TypeScript 5.2+ downlevelling;
  on Node 22 call `[Symbol.asyncDispose]()` yourself).
  `sandbox.toJSON()` returns a `SandboxHandleJSON` (exported from
  `@daytona/sdk/v2`) snapshot without credentials or URLs, exactly what the
  Python SDK's `to_json()` writes for the same sandbox (timestamps kept as the
  server's strings). Reconnect with `await daytona.v2.get(...)` using the
  sandbox id it carries.
  The read-only `sandbox.accessToken` getter is the sandbox-scoped bearer the
  handle currently authenticates with: from create, a caller override, or a
  minted token. It is `undefined` until known and is never serialized.
  Toolbox calls (files, processes, git, ...) are sent this token only, never
  your API key or project token: when the handle holds no valid token and
  cannot mint one, the call rejects with the mint's error.
  The toolbox URL the API returns is used over `https` only (plain `http`
  only for `localhost`, `127.0.0.1` and `[::1]`, or when your API URL itself
  uses `http`); any other rejects toolbox calls, `fs.presigned*Url()` and
  `mcp.endpoint()` with `BadRequestError` before anything is sent.
  Build-context part URLs follow the same rule. A `toolboxUrl` you pass
  yourself is used as given.
  To hand one sandbox to an agent framework, use
  [`sandbox.mcp.endpoint()`](#sandbox-mcp-for-agent-frameworks).
  Sandbox metadata is read-only: use methods such as `setLabels()` to update it
  and `refreshData()` to reload it. Sandboxes expose `labels`, `cpu`, `cpuMax` (cores; 1 core =
  2 vCPUs; a macOS core is one Mac CPU), `memoryMib`, `memoryMaxMib`,
  `diskMib`, `diskMaxMib` (MiB), `sandboxClass`, `region`,
  `persistent`, `kvm`, `spot`, `spotEvictedAt`,
  `lifecyclePolicy`, `forkedFrom`, `user`, `error`, and the `createdAt` / `updatedAt` /
  `startedAt` / `stoppedAt` timestamps (RFC 3339 strings; network policy is read through `getNetworkPolicy()`),
  and `sshGatewayHost` / `sshGatewayPort`, the SSH gateway of the sandbox's region (reported by
  `get()` / `refreshData()`; list and search items may omit it, and a `create*()` / `fork()` handle has
  none until a read, so call `refreshData()` first): connect with
  `ssh -p <port> '<sandbox id>#<token>@<host>'` and a token from `createAccessToken({ operations: ['ssh'] })`.
  A handle from `create*()` holds only what the create response carries (id,
  name, state, image, reservation and, when reported, the lifecycle policy)
  plus what the request fixed (`sandboxClass`, `region`, an `img_` / `snap_`
  id you passed) until something reads the sandbox. A terminal create response
  throws instead, even with no wait. Otherwise a create returns with no
  wait and no read when its response already reports the sandbox started (the
  usual case), when `waitSeconds` is 0, or when refused attempts, retry
  pauses and the server's hold used up a
  finite `waitSeconds`; otherwise it waits as every wait does (see
  [How waits work](#how-waits-work)).
  Call `refreshData()` before reading `cpu`, `memoryMib`, `diskMib`, their limits,
  `labels` or any other field the response does not report. Until then they
  are `undefined` (unknown). A `fork()` handle holds the fork's detail read,
  made before its wait (a fork wait decided by a target event adds none);
  with `waitSeconds: 0`, or when that read fails, it is the same as a create
  handle. `state` is `'unknown'` before a
  status is known. Absent values are `undefined` throughout the SDK's models,
  never `null`.

Resource models use readonly camelCase fields: for example, images expose
`sandboxClass`, `layerCount` and `bytes`; snapshots expose `sandboxClass`,
`memoryBytes` and `diskBytes` (the measured disk size, `undefined` when not
reported); volumes expose `sizeGib` and `usedBytes`. Closed SDK
enums map unrecognized values to `unknown` and preserve the original in a
`raw…` sibling, such as `sandbox.rawSandboxClass`. An image's `source` is an
`ImageSource` (exported from `@daytona/sdk/v2`) told apart by `source.type`; a
source kind a later API adds reads as its `unknown` member, with the reported
kind in `rawType`, never as an error. Timestamps are RFC 3339
strings; budget period dates are `YYYY-MM-DD` strings.

For an automatically deleted temporary sandbox:

```ts
{
  await using sandbox = await daytona.v2.create('py312', { autoDelete: true })
  await sandbox.wait({ timeoutSeconds: 120 })
  console.log((await sandbox.exec('python -V')).output)
} // waits for sandbox deletion
```

### Account

The client also reads what the credential can see about its project and
organization:

```ts
const key = await daytona.v2.currentApiKey() // name, masked display parts, project, organization,
                                             // permissions, expiry and last use; never the token
const budget = await daytona.v2.getProjectBudget() // the project's monthly spend budget (read:spending)
const limits = await daytona.v2.getLimits() // the organization's limits and usage (read:limits)
const actions = await daytona.v2.listAuditActions() // the actions the audit log records, per target type
```

`getLimits()` defaults to the API key's own organization; with `jwtToken`
authentication pass `{ organizationId }`. An undefined `limit` means
unlimited, except on the deprecated sandbox and storage counts, where the
limit is not returned. An unset budget comes back with its limit, period and spend
fields undefined.

### Sandbox labels and entrypoint logs

Use `sandbox.setLabels(labels)` to replace the label set. Pass `{}` to clear
every label but `name`. It resolves to the applied label map. The reserved
`name` label that `findByName()` matches is kept unless the new labels set it:
the sandbox is read first to learn it (one more request, not atomic with the
write), and it cannot be removed. A label key must not be empty:
`setLabels()`, the `create*()` methods and `search({ labels })` refuse one with
`BadRequestError` before any request.

```ts
const labels = await sandbox.setLabels({ team: 'sdk', env: 'ci' })
console.log(labels)
```

`sandbox.entrypointLogs()` returns the sandbox entrypoint log as a plain string.

Use `sandbox.updateEnv(env, { unset })` to update the sandbox
environment inherited by processes, PTYs and sessions started afterwards.
Running processes are unchanged; `unset` removes only values previously set
through `updateEnv()`, not image-defined environment variables. The processes that
inherit these variables can read them: pass credentials for HTTPS APIs as
[secrets](#secrets) instead.

### Secrets

Environment variables hold their values in plain text inside the sandbox. `env`
on the create methods can be read by any code in the sandbox; `updateEnv()` by
every process, PTY and session started after it; and the `env` of a process,
session, PTY, code run or interpreter context by that process, session or
context and everything it starts. Anything that code logs or uploads can carry
it too.

For a credential the sandbox's code sends to an HTTPS API, use a project secret
instead. `daytona.v2.secrets.set()` stores the value (write-only: it is never
returned) with the hosts it may be sent to, and the `secrets` option of
`create()`, `createFromBuild()`, `createMacos()`, `createWindows()` and `createGpu()` attaches it
to a sandbox; a snapshot restore takes none, and a GB10 GPU sandbox takes
neither `env` nor `secrets` yet. Attaching needs the `read:secrets` permission.
Each secret is injected under an environment variable of its own name, or under
one you choose with an alias (`{ name: 'GITHUB_TOKEN', env: 'GH_TOKEN' }`),
where the platform supports aliases. That variable holds a placeholder: Daytona
puts the real value in its place only in outbound HTTPS requests to the
secret's allowed domains, so the value never enters the sandbox. Plain HTTP
requests and other hosts do not get it. List only the hosts that need the value
in `allowedDomains`, which must not be empty: `['*']` lets the value reach any
verified HTTPS host, including one that compromised code in the sandbox
controls.

```ts
await daytona.v2.secrets.set('GITHUB_TOKEN', token, { allowedDomains: ['api.github.com'] })
const sandbox = await daytona.v2.create('py312', { secrets: ['GITHUB_TOKEN'] })
// Code in the sandbox reads $GITHUB_TOKEN as usual; here the sandbox shell expands it:
await sandbox.exec('curl -H "Authorization: Bearer $GITHUB_TOKEN" https://api.github.com/user')
```

On supported Linux sandbox configurations, `sandbox.replaceSecrets()` replaces
the secrets attached to a running sandbox (see
[Surface overview](#surface-overview)).

### Secret search

`daytona.v2.secrets.search(options)` searches secret metadata (never values).
Filter with `q`, `name`, `namePrefix`, or `allowedDomain`; bound creation and
update times with `createdStartAt` / `updatedStartAt` (inclusive) and
`createdEndAt` / `updatedEndAt` (exclusive). Use
`sort` (`name`, `created_at`, or `updated_at`), `order`, `limit`, and `cursor`
for ordering and paging. The returned `SearchResult` includes `total` and
`totalRelation` (`'eq'` for an exact count, `'gte'` for a lower bound).
With neither `sort` nor `order`, secrets come back by name, ascending; sandbox,
image, snapshot and volume searches (and the `list()` calls that read them)
default to newest first instead. `sort` and `order` default independently, so
`order` alone reverses the default field.

Search is eventually consistent. Use `daytona.v2.secrets.get(name)` when a
secret must be visible immediately after a write. `secrets.list()` now reads
search first and falls back to the list route only where search is not served.

### Attach and pull volumes

```ts
const volume = await daytona.v2.volumes.get('data', { create: true })
const sandbox = await daytona.v2.create('py312', {
  volumes: [{ volumeId: volume.id, mountPath: '/data' }],
})
if (sandbox.state !== 'started') await sandbox.wait()
const result = await sandbox.volumes.pull(volume.id, {
  requestId: 'refresh-42', // retain this caller-owned ID for retries/checks
  timeoutSeconds: 5, // seconds; default 30; fractions are allowed
})
```

`volumes` is also accepted by `createFromBuild` and `createMacos`. Each
`VolumeMount` names a `volumeId`, `mountPath`, optional `subpath` and optional
`readOnly`. Only bucket volumes support `readOnly: true`. macOS accepts
read-write disk volumes only, without `persistent: true`.

`mountPath` is an absolute path with no `..` component. The API normalizes it
(repeated slashes, `.` components and a trailing slash are removed) and
refuses `/`, any path on or beneath `/bin`, `/boot`, `/dev`, `/etc`, `/lib`,
`/lib32`, `/lib64`, `/mnt/scratch`, `/overlay`, `/proc`, `/sbin`, `/sys` or
`/usr`, and one with a control character, with `BadRequestError` (400).

Create a volume with `daytona.v2.volumes.create({ name: 'data' })`; the server
chooses its type unless you pass `type: 'disk'` (sized with `sizeGib`) or
`type: 'bucket'`. Delete one by name with `await daytona.v2.volumes.delete('data')`, or by ID with
`await daytona.v2.volumes.delete(volume.id, { idOnly: true })`. `{ idOnly: true }`
accepts an ID only and turns off the name lookup. `volumeId` takes the volume's `vol_` ID or its name;
`sandbox.volumes.pull()` takes only the ID (or UUID). With `{ idOnly: true }`
a name is refused with `BadRequestError` (400). A deleted volume can still be
read by its ID for a while, but no longer by its name.

`daytona.v2.volumes.search(options)` filters with `q`, `name`, and
`namePrefix`; `types` accepts `'disk'`, `'bucket'`, or an array of them (any
match), and `statuses` accepts `'ready'`, `'deleting'`, `'error'`, or an
array. `imported` filters imported volumes. Bound creation, update and last-use
times with `createdStartAt` / `updatedStartAt` / `lastUsedStartAt` (inclusive)
and `createdEndAt` / `updatedEndAt` / `lastUsedEndAt` (exclusive). Use `sort`
(`created_at`, `updated_at`, `name`, `used_bytes`, `last_used_at`, or `size_gib`), `order`,
`limit`, and `cursor` for ordering and paging. The `SearchResult` carries
`total` and `totalRelation` (`'eq'` for an exact count, `'gte'` for a lower
bound). Search is eventually consistent, so use
`volumes.get(nameOrId)` for read-your-writes. `volumes.list()` now reads search
first and falls back to the list route only where search is not served.

Pulling an attachment is separate from the `daytona.v2.volumes` management
service. The volume ID is the attached volume's `vol_` ID or its UUID. IDs
contain 1–128 ASCII letters, digits, underscores or hyphens. The result has `requestId`, `status` (`pulled`, `unchanged` or `pending`) and
an optional `manifestId` (`undefined` when there is none). Unknown statuses map to `unknown` with the original
value in `rawStatus`.

`timeoutSeconds` defaults to 30. Zero submits a new request, or returns a
known request's last outcome without retrying it; expiry does not cancel
accepted work. Up to 30 seconds is one request the sandbox holds for that long.
A longer wait is spent in rounds of at most 30 seconds with the same
`requestId` while the result is `pending` (a value above 2,147,483.647, about
24.8 days, has no deadline), so no request stays open for the whole wait.
Retry a `pending` result, or a caught `ServiceUnavailableError` /
`RateLimitError`, with the **same requestId** and a timeout above zero. The SDK
never retries an error automatically or generates an identity. Rate-limit errors expose `requestId`
and `retryAfterMs` when supplied by the API.

Availability depends on API support and may return
`ServiceUnavailableError`. Replay is scoped to the current attachment
session. `unchanged` does not assert that the local attachment has no edits.

### Create sources

Fast path: create from a registered image name or `img_…` id.

```ts
await daytona.v2.images.pull('python:3.12', { name: 'py312' })
const linux = await daytona.v2.create('py312', { waitSeconds: 60 })
const snapshot = await daytona.v2.createFromSnapshot('worker-after-setup', { waitSeconds: 60 })
```

`create()` and `createFromBuild()` can provision a Linux desktop with
`desktop` (`DesktopConfig`): `environment` is `'xfce'` or `'gnome'`, and
`resolution` is 1024×768, 1280×720 or 1920×1080. An omitted member uses the
default, so `{ desktop: {} }` gives XFCE at 1280×720. GNOME needs limits of at
least 2 cores and 8192 MiB (XFCE: 1 core and 2048 MiB); lower limits are refused
with `BadRequestError`.

```ts
const sandbox = await daytona.v2.create({
  desktop: { environment: 'gnome', resolution: { width: 1920, height: 1080 } },
  resources: { cpuMax: 2, memoryMaxMib: 8192 },
})
await sandbox.refreshData()
console.log(sandbox.desktop) // { environment: 'gnome', rawEnvironment: 'gnome', resolution: { ... } }
```

Desktop creates are available only where the deployment enables them;
elsewhere the create rejects with `FeatureNotEnabledError` (403
`FEATURE_NOT_ENABLED`). `sandbox.desktop` is the desktop the sandbox was
created with (for a restored or forked sandbox, the one captured from its
source). On macOS `sandbox.desktop` is always `undefined`, even if you set
`desktop.resolution` at creation. Use `await sandbox.computerUse.display.info()`
for the live display size.

`sandbox.desktop` is read from every response that carries it: `get()`,
`refreshData()` and `list()` / `search()` items. It is `undefined` for a
sandbox without a desktop, and on a `create*()` or `fork()` handle until it is
read (`refreshData()`), since those responses have no such field. A wait's
batched read omits it and keeps the value the handle has.

`kvm: true` on `create()` or `createFromBuild()` creates the sandbox with
nested virtualization: it boots with `/dev/kvm`, so it can run virtual
machines of its own (an Android emulator, a nested hypervisor). Omitted, the
server default (false) applies.

```ts
const sandbox = await daytona.v2.create('py312', { kvm: true })
console.log(sandbox.kvm) // true
```

The organization must have kvm sandboxes enabled; otherwise the create rejects
with `FeatureNotEnabledError` (403 `FEATURE_NOT_ENABLED`). A kvm sandbox cannot
be persistent and cannot have volumes, project secrets, a desktop or a network
policy; the API rejects such a create with `BadRequestError` (400
`BAD_REQUEST`). `sandbox.kvm`
holds the requested value on the `create*()` handle (`undefined` when the
create left it to the default) and is read from `get()`, `refreshData()` and
`list()` / `search()` items.

Slow path: build first, then create.

```ts
const builder = ImageBuilder.fromRegistry('python:3.12').pipInstall('numpy').workdir('/workspace')
const sandbox = await daytona.v2.createFromBuild(builder, {
  resources: { cpu: 2, memoryMib: 4096 },
  buildTimeoutSeconds: 600,
  waitSeconds: 60,
})
```

`ImageBuilder.env()` values are literal: the image gets exactly the string you
pass (`$PATH` is not expanded); a blank value, or one with a control character
(such as a newline), is rejected.

`createFromBuild()` always waits for the image build before creating a sandbox.
`buildTimeoutSeconds` bounds only the build (omitted, `0` or a value above about
24.8 days means no deadline);
a failed build throws `ImageBuildFailedError`, and an expired build budget
throws `ImageBuildTimeoutError` (a `RequestTimeoutError`); both carry the
image's `imageId`. Exhausting the create budget while the image is pending,
or finding less than one second left when it is ready, also throws
`ImageBuildTimeoutError` with `imageId` and creates no sandbox.
A timed-out build keeps running: follow, wait on or delete
it by that id. A suspended organization or a project at its monthly budget
refuses a new Dockerfile build (`OrgSuspendedError` /
`ProjectBudgetExceededError`); a bare registry builder is an import, which only
the sandbox create can refuse. The
sandbox then gets the full, independent
`waitSeconds` budget.

For a Dockerfile build, an explicit positive `createTimeoutSeconds` is one
budget for the image's wait for a builder plus the sandbox's wait for capacity.
The build's reported run time is not counted; when the image reports no last
build, the whole image wait counts. The clock starts after the build is submitted and its first status is read. Omitting it leaves the server default, and `-1` the server
maximum, for the sandbox step only. If the image's wait uses up that budget,
`ImageBuildTimeoutError` is thrown without creating a sandbox.
An explicit `0` throws `BadRequestError` before build submission, for any builder.
For a bare registry import, only `buildTimeoutSeconds` bounds the image wait;
the full create timeout applies to the sandbox step.

In Node.js, a builder can copy local files into the image. `addLocalFile`,
`addLocalDir` and `pipInstallFromRequirements` check the path when they are
called and read it when the image is built: the SDK packs the rendered
Dockerfile and the files into a build context and uploads it (up to 1 GiB; an
unchanged builder reuses its earlier upload). A directory's own
`.dockerignore` excludes entries as `docker build` would. Outside Node.js these
methods throw `NotSupportedError`.

```ts
const builder = ImageBuilder.debianSlim('3.12')
  .pipInstallFromRequirements('requirements.txt')
  .addLocalDir('src', '/app')
  .workdir('/app')
  .cmd('python', 'main.py')
const sandbox = await daytona.v2.createFromBuild(builder, { buildTimeoutSeconds: 600 })
```

To build an existing Dockerfile with its directory as the context, pass the
directory to `images.buildFromContext()`; it uses `<dockerfile>.dockerignore`
next to the selected Dockerfile when present, otherwise `.dockerignore` at
the context root, the way `docker build` does:

```ts
let image = await daytona.v2.images.buildFromContext('./service', { dockerfile: 'Dockerfile', name: 'service' })
image = await daytona.v2.images.get(image.id, { wait: 'ready', timeoutSeconds: 600 })
```

A build that uploads a build context (local files, `buildFromContext()`)
needs a region where the platform accepts build contexts; elsewhere it throws
`ServiceUnavailableError` (503) naming the region. To build in a region that
does, pass `region` to `createFromBuild()`, or `builderSandbox: { region: '<region>' }`
to `images.build()` or `images.buildFromContext()`.

`waitSeconds` is the create wait budget in whole seconds (default 60).
`waitSeconds: 0` returns as soon as the create is accepted, unless its response
already reports `failed`, `lost`, `deleting` or `deleted`. Every `create*()`
throws `SandboxTerminalStateError` on those responses or a terminal state
reached during its wait; a sandbox no longer found during that wait throws
the same error with state `destroyed`. Its `operation` is `create`, and its
`sandboxId` lets you retrieve or delete the sandbox. A spent wait budget or
a failed SDK or API read, with no terminal report pending, still returns the
handle; check its state before doing
work. A failure of the create request itself still throws. `createTimeoutSeconds` is the server-side queue/boot budget in
whole seconds: `-1` asks the server to apply its maximum, and any other value
must be from 1 to that maximum, which the deployment sets (a day by default);
the API refuses `0`, and values above that maximum, with 400.

Linux sizing uses `resources: { cpu, cpuMax, memoryMib, memoryMaxMib, diskMib,
diskMaxMib }`. CPU is in cores; memory and disk are integer MiB from 1 to
2147483647. Sandbox reads expose these same MiB fields. Inside a Linux sandbox, `nproc` reports
the CPU limit (`cpuMax * 2` vCPUs), while memory can start near the guaranteed `memoryMib`
and grow on demand up to `memoryMaxMib`: `/proc/meminfo` and `free` show the
memory present now, and `sandbox.metrics()` reports the limit as the total.
A GPU sandbox holds all its memory from boot; `memoryMaxMib`, when given,
must equal `memoryMib` (give both), and the API refuses memory below the GPU
type's per-card minimum with 400 (`gb10` has none and defaults like a CPU sandbox).
`createFromSnapshot()` inherits the
snapshot's configuration and accepts no resources, CPU selectors, environment,
volumes, secrets or network policy options.

`images.get(id, { wait: 'ready', timeoutSeconds: 60 })` and
`snapshots.get(id, { wait: 'ready', timeoutSeconds: 60 })` perform a bounded
readiness wait in seconds, repeating holds of at most 60 seconds until the
artifact is `ready`, `failed` or `error`, and return it for you to check its
status. A budget that runs out first throws `RequestTimeoutError`; a budget
above the timer maximum (about 24.8 days) waits without a deadline. An early
non-terminal response pauses up to one second before retrying. Omitted or zero
`timeoutSeconds` sends one hold of the server's default length and returns what
the server reports.
`sandbox.captureImage({ name: 'after-setup' })` captures a named, permanent
image from a sandbox; `sandbox.captureImage({ idleExpirySeconds: 3600 })`
captures an anonymous one that is deleted after that long unused (idle expiry
applies only to anonymous images: passing both is a 400). Wait for either with
`images.get(image.id, { wait: 'ready' })`. `sandbox.createSnapshot(name)` captures a snapshot of a running Linux sandbox, memory included. A macOS sandbox cannot be
snapshotted (pausing a persistent one keeps its memory), and the API answers 409 for a
sandbox with an attached volume or whose saved state is unavailable, and for a
snapshot name that already exists. Both need
`write:sandboxes` in addition to `write:images` / `write:snapshots`; without it
they throw `ForbiddenError` (403).

### macOS sandboxes

A macOS sandbox runs on a dedicated Mac reserved by your organization. Create
one with `daytona.v2.createMacos(image, options)` (`POST /sandboxes/macos`).
`create()` makes Linux sandboxes.

Set `desktop: { resolution: { width: 1920, height: 1080 } }` on `createMacos`
to choose the desktop size in pixels: 1280×800 (default), 1600×900 or 1920×1080.
The size applies to screenshots, recordings and mouse coordinates too.
To request any size, even 1280×800, check that
`reservation.software?.features.includes('desktop_resolution')` is true.
Otherwise omit `desktop` to use the default, or choose another reservation.

`image` is a macOS image name
such as `base-macos`. Set `resources: { cpu, memoryMib, diskMib }`:
`cpu` is an integer number of physical cores (at
least 4), `memoryMib` is integer MiB (at least 4096), and `diskMib` is integer
MiB (at least 81920, including macOS). Omitted values use the model's default
sandbox size (`defaultSize`). A create from a captured image that omits
`diskMib` gets the image's disk size, and a smaller one is refused. The size
is fixed at creation.
The resulting sandbox reports its assigned resources (`sandbox.memoryMib` and
`sandbox.diskMib`, and `sandbox.reservationId` for the reservation).
`name`, `idempotencyKey`, `waitSeconds` and
`createTimeoutSeconds` work as on `create()`: a named create derives its
idempotency key from the name and stamps `labels.name`.

Creating a macOS sandbox, starting a stopped or paused one, reserving a Mac or
renewing a reservation, and turning a reservation's auto-renew on require macOS
access to be enabled for your organization: otherwise the API answers `403`
`FEATURE_NOT_ENABLED` (thrown as `FeatureNotEnabledError`). Reading sandboxes
and reservations, turning auto-renew off, `pause()` and `resume()` are not gated.

Find available regions and their regional API endpoints with `daytona region list`.
Use `daytona.v2.macModels.catalog({ region: '<region>' })` or
`daytona mac-model list --region '<region>'` to discover available Mac models
and current prices. Replace `<region>` and `<model>` in the examples with
values from these catalogs. When using a regional API endpoint, set
`DAYTONA_V2_API_URL` before creating the client. Against an API that does not
serve the region, `createMacos` throws the API's `ConflictError`; the SDK
does not send the create anywhere else.

A sandbox without a size uses the model's default sandbox size:

```ts
await daytona.v2.createMacos('base-macos')
// Or choose resources explicitly:
await daytona.v2.createMacos('base-macos', { resources: { cpu: 4, memoryMib: 8192, diskMib: 102400 } })
```

A reservation reserves one physical Mac of a named model. Set CPU, memory,
and disk sizes when creating each sandbox. `daytona.v2.macModels.list()` lists
each model's resources, sandbox disk space, `maxSandboxes`, and `defaultSize`,
the size that omitted values use. The disks and disk volumes of the sandboxes
on one Mac at once must fit its `sandboxDiskMib`.
Reserve a Mac, then create a sandbox using the model's default size:

```ts
const reservation = await daytona.v2.reservations.create({ region: '<region>', model: '<model>' })
await daytona.v2.createMacos('base-macos', { region: '<region>', reservation: reservation.id, persistent: true })
```

Stop and pause need a persistent sandbox (`persistent: true`), which keeps its
disk and machine across stop and start, and its memory across pause and
resume. A start can run on any Mac of the organization; after a start on a
different Mac, iCloud asks the user to sign in again. Delete erases the disk.
A reservation end or a Mac failure stops a persistent sandbox that has started
and never deletes it; a Mac failure can lose its most recent writes. An ephemeral sandbox ends
with its reservation, or with its Mac when that Mac fails.

`reservation` picks the Mac reservation. Omitted, the sandbox goes on any reservation of your
organization in the region with room for its size, or, when none has room and
your organization's auto-reserve setting is on, the server buys a reservation of the
cheapest model that fits. `reservation: 'new'` always buys such a reservation for the
sandbox (`autoRenew` and `model`, the Mac model to buy instead of the
cheapest that fits, are accepted only here). `caCertificates` (at most 4
PEM strings) adds CA certificates that processes the sandbox's daemon starts
trust through the CA bundle variables (`SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`,
`NODE_EXTRA_CA_CERTS`, ...), as does the platform's egress proxy for the
sandbox's upstream connections; apps that use the macOS system trust store do
not trust them; `sandbox.caCertificateFingerprints` reads back their
SHA-256 fingerprints. A reservation ID targets that
reservation. Acceptance does not guarantee capacity; the sandbox can wait for room
or time out. Reservations are billed per period, whose length the catalog
reports (`MacPrice.periodSeconds`, and `MacReservation.periodSeconds`);
`periods` buys or renews several at once, up to the region's
`maxReservationPeriods` in the catalog. A reservation can be bought per term
instead, with `termDays` (1 or 30 days, priced per model in the catalog's
`MacPrice.termPrices`; automatic renewal adds one term of the same length,
and `MacReservation.termDays` reports it); without `model`,
`reservations.create()` reserves the region's default model and never upgrades
an unavailable model to another one.

`daytona.v2.macModels.catalog({ region })` (`GET /mac-catalog`) shows, per
model, how many Macs a purchase can reserve now (`available`, advisory) and the
`price` of one reservation (absent when pricing is unavailable in the region).
`reservations.createBulk()` reserves several Macs of one model in one request:
all of them, or none if fewer are free or fit under the organization's Mac
reservation limit, unless `minCount` accepts fewer. A purchase at that limit
throws `LimitExceededError` (a `RateLimitError`) with `limit ===
'max_mac_reservations'`. A bulk purchase throws it when fewer than `minCount`
fit under the limit, which is checked first, and `ConflictError` with code
`NO_MAC_AVAILABLE` when fewer than `minCount` Macs are free. Every purchase and
renewal carries an idempotency key; pass your own so a retry after a lost
response neither reserves more Macs nor pays for a second period:

```ts
const catalog = await daytona.v2.macModels.catalog({ region: '<region>' })
const batch = await daytona.v2.reservations.createBulk({ region: '<region>', model: '<model>', count: 3, idempotencyKey: 'nightly-macs' })
console.log(`reserved ${batch.reserved} of ${batch.requested} Macs`)
await daytona.v2.reservations.renew(reservation.id, { idempotencyKey: `renew-${reservation.id}-2` })
```

The dashboard's desktop view opens the Mac's screen through your authenticated
dashboard session. Click once in the desktop before typing, because macOS
drops keys for the first few seconds of each connection. Customers cannot end
a Mac reservation before its 24-hour period.

Without a reservation to use, a macOS create throws `ConflictError` with
`code === 'NO_ACTIVE_RESERVATION'` (or `NO_FREE_SLOT` when no reservation has room
for the size; `MAC_DISK_FULL` when the reservations with room have no free disk
space; `AUTO_RESERVE_LIMIT_REACHED` when auto-reserve holds its maximum number
of reservations; or `NO_MAC_AVAILABLE` when buying a reservation, with `reservation: 'new'`
or through auto-reserve, finds no fitting Mac in the region). Buying a
reservation when the organization holds its Mac reservation limit throws
`LimitExceededError` with `limit === 'max_mac_reservations'` instead.
`MAC_DISK_FULL` never buys a reservation. `RESERVATION_UNAVAILABLE` means that
the Mac of the reservation you named isn't starting sandboxes at the moment. It
has nothing to do with the size, so a smaller sandbox does not help. Create
without `reservation` to use another of your Macs, or name another reservation.
Starting a stopped or paused macOS sandbox
(`start()`) uses its disk and size on any Mac of the organization; it throws
`NO_FREE_SLOT` when no Mac has space for its size and `MAC_DISK_FULL` when the
Mac with space is low on free disk space. With no Mac
reservation in the region and auto-reserve on, the start buys one, so it can
fail as a create that buys one does, `LimitExceededError` with
`limit === 'max_mac_reservations'` included. A start, `fork()` or
`captureImage()` throws `ConflictError` with `code === 'DISK_NOT_READY'` while
the sandbox's disk is not ready yet; retry later. Reservations report `model`,
`capacity`, `resourcesUsed`, `origin` (`explicit` or `auto`), `autoRenew`
and `renewalError`; `reservations.update(id, { autoRenew })` changes renewal
on a live reservation. `software` tells the `version`, `buildSha` and `builtAt`
of the software on the reservation's Mac, and in `features` the create options
that Mac supports, which can differ between your Macs. They carry the API's
names: for example, `network_policy` is the create option `networkPolicy`, and
`ca_certificates` is `caCertificates`. A create that names the reservation and uses an option
that is not listed is refused. An option this release does not know reads
`unknown` there and keeps its name in `rawFeatures`. `software` is absent when
the reservation is not active, when its Mac is offline, and when the API does not
report it.
A Mac that has just stopped reporting can still show its last report.
An organization over its Mac reservation limit, after a plan downgrade for
example, keeps every Mac until the end of the period it paid for, but the
reservations above the limit do not renew: their `autoRenew` turns off and they
end at the end of that period. `reservations.renew()` of such a reservation
throws `LimitExceededError` with `limit === 'max_mac_reservations'`.

`pause()` and `resume()` work on persistent macOS sandboxes. `pause()` saves
the sandbox's memory on its Mac and waits for `paused`; `resume()` puts the
sandbox in `assigned` and waits for `started`. A paused sandbox keeps its
memory on its Mac. With auto-renew on, it keeps its reservation renewing;
otherwise the sandbox is stopped, with its disk, before the reservation ends.
Once that reservation is ending, `resume()` throws `ConflictError` with
`code === 'NO_ACTIVE_RESERVATION'`: the memory is on that Mac, so another
reservation cannot take the sandbox over; after the end, `start()` starts it
under another reservation.
`sandbox.macBootMode` reports how the macOS sandbox resumed; `sandbox.error`
provides additional details when resuming fails.

A macOS `fork()` copies the disk only: omit `memory` or pass `memory: false`
(`memory: true` answers `NOT_SUPPORTED_FOR_CLASS`). A fork of a running macOS
sandbox boots with a fresh machine identity; a fork of a paused or stopped
one remains `stopped`. `fork({ waitSeconds })` (default 60; `0` returns once
accepted) waits for `started` for a running source, and `stopped` for a paused
or stopped source. If the budget expires first, it returns the handle even
though the fork has not reached that state; check `fork.state`. For a running
source, `fork.wait()` keeps waiting for `started`; for a paused or stopped
source, use `fork.wait({ until: 'stopped' })`.

### Windows sandboxes

`daytona.v2.createWindows(image, options)` (`POST /sandboxes/windows`) creates a
Windows sandbox from a Windows image name or `img_…` id. `resources`, `env`,
`labels`, `ports`, `secrets`, `spot`, `persistent`, `lifecyclePolicy`,
`networkPolicy`, `region`, `name`, `idempotencyKey`, `waitSeconds`,
`createTimeoutSeconds` and `autoDelete` work as on `create()`; there is no
`volumes`, `user`, `desktop`, `kvm`, `cpuArch` or `cpuType`.

```ts
import { Daytona } from '@daytona/sdk'

const daytona = new Daytona()
const sandbox = await daytona.v2.createWindows('<windows-image>', {
  resources: { cpu: 2, memoryMib: 8192 },
  persistent: true,
})
console.log((await sandbox.exec('hostname')).stdout)
await sandbox.delete()
```

`cpuMax` is at most 16 cores, which is also the default. With
`persistent: true` the disk survives `stop()` and `start()`. A lifecycle policy
can stop a persistent Windows sandbox, and pause it where the organization has
Windows pause enabled; `wakeOnRequest` is Linux only. The API refuses a
network policy's `outboundProxy` and `passthroughDomains` with
`BadRequestError`. While domain rules are not available on Windows sandboxes, it
also refuses `allowDomains`, and any network policy together with `secrets`. An
operation a Windows sandbox
does not support throws `NotSupportedForClassError` (409).

Windows sandboxes must be enabled for the organization; otherwise the API
answers `403` `FEATURE_NOT_ENABLED` (`FeatureNotEnabledError`).

### GPU sandboxes

`daytona.v2.createGpu(image, options)` (`POST /sandboxes/gpu`) creates a
sandbox with GPUs passed through, from a registered image name or `img_…` id.
`gpuType` picks the type: a `GpuType` (`import type { GpuType } from
'@daytona/sdk/v2'`; `'gb10'`, `'h100'`, `'rtx-pro-6000'`, `'t4'`), any other type name
as a string (sent unchanged), or a list of them in order of preference; omitted, the platform's
default type is used. `gpuCount` is the number of GPUs (default 1). The API
checks types and counts and answers `BadRequestError` naming the valid
values. `resources`, `env`, `labels`, `ports`, `volumes`, `secrets`, `user`,
`lifecyclePolicy`, `networkPolicy`, `region`, `name`, `idempotencyKey`,
`waitSeconds` and `createTimeoutSeconds` work as on `create()`.

GPU sandboxes are never persistent: `stop()`, `start()` and `pause()` do not
apply to them, a lifecycle policy that stops or pauses is refused, and there
is no `persistent`, `spot`, `cpuArch` or `cpuType`. Delete a GPU sandbox when
you are done with it.

```ts
import { Daytona } from '@daytona/sdk'

const daytona = new Daytona()
const sandbox = await daytona.v2.createGpu('img_abc', { gpuType: 'gb10', region: '<region>' })
console.log((await sandbox.exec('nvidia-smi')).stdout)
await sandbox.refreshData()
console.log(sandbox.sandboxClass, sandbox.gpuCount, sandbox.gpuType) // linux 1 gb10
await sandbox.delete()
```

`'gb10'` is a whole NVIDIA DGX Spark. The API currently refuses a GB10 create
whose `gpuCount` is not 1, whose `gpuType` lists GB10 beside another type, or
whose image was not imported from a registry (`daytona.v2.images.pull(...)`),
and a GB10 sandbox takes no `env`, `secrets`, `user`, `ports` or `volumes`
yet. A Spark runs one sandbox at a time: when every Spark in the region holds
one, the create throws `ServiceUnavailableError` (503), which is retryable;
retry after one is deleted.

The handle a create returns has `sandboxClass` `undefined` until a read
reports the class (`refreshData()`, or a read made by its wait). The SDK does
not guess it, because it can depend on the type: `'gpu'` for passed-through
cards, while a GB10 sandbox is expected to report `'linux'`, as the platform
runs a DGX Spark sandbox as a Linux sandbox. One SDK check uses the class: a
sandbox of class `'gpu'` cannot be forked, so a waiting `fork()` reads the
class first when it is not known and refuses `'gpu'`, while
`fork({ waitSeconds: 0 })` sends the request unchecked and the API decides.
`gpuCount` is `undefined` until a read reports it, and `0` is a reported
count, which Linux and macOS sandboxes may report; a DGX Spark sandbox
reports `1`. `gpuType` is the type the sandbox was placed on (`'h100'`, or
`'gb10'` for a DGX Spark; with a preference list, the type it got), a
`GpuType` or a type this SDK does not list, kept as reported. It is
`undefined` until a read reports it, for a sandbox without GPUs, while a GPU
sandbox is not yet placed on a machine, and when the API reports an empty
type. Search filters by class with
`sandboxClass: 'gpu'`.

Some GPU capacity is offered only in a region that contains other locations:
`daytona region list --class gpu` (`GET /regions`) lists the regions that
declare GPU support, plus any that declare no classes, which may run any; a GPU
create can name one of these whose AVAILABLE is `true`, and that region's row
in `GET /gpu-catalog` covers only the locations inside it that have no row of
their own.
`sandbox.region` is the region the sandbox reports,
read from the create response as soon as `createGpu()` resolves (an API that
sends none leaves the requested region, else the id's region tag), so a GPU
sandbox can report such a containing region. The tag at the end of a sandbox
id is opaque: read the region from `sandbox.region`, never from the id.

GPU sandboxes must be enabled for the organization; otherwise the API answers
`403` `FEATURE_NOT_ENABLED` (`FeatureNotEnabledError`). While the
organization's GPU access is under review it answers `403`
`GPU_ACCESS_UNDER_REVIEW` (`ForbiddenError`), and without a paid balance that
covers GPU usage `402` `INSUFFICIENT_BALANCE` (a `DaytonaError` with that
`code`).

### Processes

`sandbox.exec()` is the root alias of `process.run()`. `process.run()` awaits a
command and returns a `ProcessResult`: `stdout`, `stderr`, `output`, the log
frames it read them from (`logs`), and how the process ended (`reason`,
`exitCode`, `signal`). `exitCode` and `signal` are set only when the sandbox
reported them; `reason` is always set (`'unknown'` with the value on
`rawReason` for one this release does not know). `run()` reads the output back
from the process log, so its `keepLogs` takes `'on_exit_ttl'` (default) or
`'until_cleanup'`, not `'none'`. It returns no handle to write to, so it
refuses `stdin: 'open'`: use `start()` for a process that reads stdin.

Once the process has ended, `run()`, `session.run()` and `interpreter.run()` /
`sandbox.runCode()` read its log a page at a time. That read ends at the log's
end or at a position it has already read, and stops at 4,096 pages or 256 MiB
of frame data, far above what a sandbox keeps of one process's log: past either
it throws `PayloadTooLargeError` (413, `PAYLOAD_TOO_LARGE`, source `SDK`)
rather than return part of the output. Read such a log with
`ProcessHandle.logs()` a page at a time, or follow it with `streamLogs()`. A
result whose `reason` is `'timed_out'` reads at most eight pages instead. A PTY
connection that reads the log of a process that ended before it opened stops
at the same limits, after its first page, with the same error.

`run()`, `session.run()` and `ProcessHandle.wait()` wait in rounds: the
sandbox holds each request for at most 30 seconds (its read is bounded at 35
seconds), however long the `timeoutSeconds` (or with none), so a network path
that drops long, quiet connections costs one round, which the wait retries,
not the whole wait. The request that starts the
process is never retried: when it fails, the process may already be running.

`run()`, `session.run()`, `ProcessHandle.wait()` and `logs()` take a `signal`
(an `AbortSignal`). Aborting it ends the call: the request in flight is closed,
nothing more is sent, and the call rejects with the SDK's cancellation error,
a `DaytonaError` with `statusCode` 499, `code` `'REQUEST_CANCELLED'` and
`source` `'SDK'`, whose `cause` is the signal's reason (a cancelled file
transfer throws `TransferCancelledError`, which carries the same status, code
and source). A signal that is already aborted sends no
request, so the command never starts. `streamLogs()` also takes a `signal`;
aborting it ends the stream with the runtime's `AbortError`, as `fetch` does.
Aborting stops
the SDK, not the process: one that started keeps running in the sandbox until
it exits or its `executionTimeoutSeconds` stops it. To be able to stop it,
`start()` it and `kill()` the handle (`start()` takes no `signal`, so check
for an abort that arrived while it ran):

```ts
const controller = new AbortController()
const handle = await sandbox.process.start('npm test', { executionTimeoutSeconds: 600 })
const stop = (): void => void handle.kill().catch(() => undefined)
if (controller.signal.aborted) stop()
else controller.signal.addEventListener('abort', stop, { once: true })
const result = await handle.wait({ signal: controller.signal })
```

`process.start()` (and `session.start()`) sends `keepLogs: 'on_exit_ttl'`
unless you pass another value: the sandbox keeps the record and log for a while
after the process exits; `'until_cleanup'` keeps them until the process is
deleted, and `'none'` keeps no log.

`process.start()` returns a detached `ProcessHandle` you can serialize
(`toJSON()`, a `ProcessHandleJSON` the Python SDK reads too) and reconnect to
on any worker (`process.connect(json or id)`); handles come from the SDK,
never from a constructor. Handles offer cursor-replayable `logs()`,
`streamLogs()` with resume, `wait()`, `writeStdin()` for exec and pty handles,
`closeStdin()` (EOF) for exec handles (on a pty the sandbox answers
`BadRequestError` (400): write `'\x04'`,
Ctrl-D, to end its input in the terminal's default canonical mode at the start
of a line; a raw-mode program reads the byte as data), `delete()` (stopping it first if running; a running interpreter
execution, or a session command that does not stop within 5 s, is refused:
delete its context or session), signal-aware `kill()` with escalation,
`resize()` and a websocket `attach()`. `streamLogs()` yields one
`StreamLogEvent` per server event of a supported type (an event of another
type is skipped), each carrying its resume `cursor`, and stops after `eof`
(`StreamLogFrameEvent`, `StreamLogStateEvent`, `StreamLogWarningEvent`,
`StreamLogEofEvent`, told apart by `type`); a stream error throws its typed
error. With `{ encoding: 'base64' }`, `logs()` and `streamLogs()` return each
frame's `data` as standard padded base64, which `Buffer.from(data, 'base64')`
or `atob()` decodes. The sandbox ends the stream with `eof`, so an iteration that ends
normally has the whole log; a stream cut short, or one that ends without
`eof`, throws `ConnectionError`: call `streamLogs({ cursor })` again with the
last event's cursor. Every duration is in seconds: `timeoutSeconds` is the caller wait
budget (omitted or `0` waits unbounded), `executionTimeoutSeconds` the process
deadline for server-managed runs that support one (omitted or `0`: no
deadline), and
`kill({ escalateAfterSeconds })` the escalation delay (at most 600; `escalateTo`
needs it). Signals are bare names (`'TERM'`, not `'SIGTERM'`; `kill()` matches
them case-insensitively), in `kill()` and in what `wait()` and `get()` report.
`kill()` sends `TERM` by default, which an interactive shell (a pty's default
shell, from `pty.start()` with no command) ignores: stop one with `{ signal: 'HUP' }` or `{ signal: 'KILL' }`, or pass
`escalateAfterSeconds` to follow `TERM` with `KILL`. Reconnected
`kind:'code'` handles remain replay/control handles (`logs()` / `wait()` /
`kill()`), not a way to recover a parsed `InterpreterResult` on another worker.

`pty.start(command?, { terminal: { cols, rows }, cwd, env, name, tag, user,
shell, login, stdin, executionTimeoutSeconds, keepLogs })` starts an interactive
terminal (80×24 when `terminal` is omitted; `cols` and `rows` are 1 to 65535, and a Windows sandbox refuses more than 32767;
`TERM` is `xterm-256color` unless `env` sets it; `stdin` defaults to `'open'`,
`keepLogs` to `'until_cleanup'`); `pty.attach()` takes the same options and also
connects to it, delivering the terminal's output from its start (what it wrote
before the connection opened included; with `keepLogs: 'none'` the sandbox
drops the log when the process ends, so the output of one that ends before the
connection opens is not delivered). `handle.attach()` connects to a running
PTY with live output only; `handle.attach({ cursor })` first replays the output
after a log cursor (from `logs()` or `streamLogs()`). The connection's
`readable` ends when the terminal closes and throws `ConnectionError` when the
connection is lost or the cursor is refused; a refused connection rejects with
the process's own error where there is one (`ProcessNotFoundError` for a
process that does not exist). In Node.js, Bun and Deno 2.5 or later the
connection sends its credential in the `Authorization` header. A browser
WebSocket cannot send headers, so there the credential goes in the URL, and
only a sandbox access token whose lifetime is at most 300 seconds is put there: with
an API key or JWT client the SDK mints one for each connection (process access
only, valid for 60 seconds; the credential needs permission to mint sandbox
access tokens), and a sandbox given its own `accessToken` uses it only if it is
such a token (mint it with `createAccessToken({ operations: ['toolbox:exec'],
ttlSeconds: 60 })`, for example). Any other credential (an API key, the token a
create returned, a longer-lived token) is never put in a URL: such an attach
throws `UnsupportedOperationError`. `pty.list()` is the PTY-only view of
`process.list({ kind: 'pty' })`, and `pty.delete(id)` kills then cleans up that
PTY record.

### Sessions

Create one persistent shell when commands need shared state. Commands run one
at a time, in order; `cd`, exports, and functions carry over. Set `cwd`, `env`,
`shell`, and `login` at creation, not on each command.

```ts
const session = await sandbox.process.createSession({ cwd: '/tmp', env: { CI: '1' } })
await session.run('export GREETING=hello')
const result = await session.run('echo "$GREETING"', { timeoutSeconds: 10, executionTimeoutSeconds: 30 })
const handle = await session.start('sleep 300')
await handle.kill({ signal: 'INT' }) // interrupts this command; the session survives
const info = await session.get() // includes the shell's current cwd
const reconnected = sandbox.process.connectSession(session.toJSON()) // or session.id
await reconnected.delete() // ends the shell and removes its commands
```

`session.run()` returns `ProcessResult`; `session.start()` returns `ProcessHandle`.
`timeoutSeconds` is the caller's wait budget; `executionTimeoutSeconds` stops the
command, not the session (a command that has not stopped 5 seconds after its
timeout ends the session instead of blocking it). `await using session = ...` deletes
the session on scope exit. List sessions with `process.list({ kind: 'session' })`
or commands with `process.list({ sessionId: session.id })`. Plain `process.run()`,
`process.start()`, and `sandbox.exec()` do not accept `sessionId`.
Sessions survive pause/resume but not sandbox stop/start (pause, resume and
stop need a persistent sandbox; see
[Waiting for lifecycle states](#waiting-for-lifecycle-states)); reconnecting never
creates a replacement for a missing or ended session.
In dash, BusyBox `sh` and mksh, an interrupt leaves only the
innermost shell function or sourced file; bash and zsh leave the whole command
(bash older than 4.4, macOS's `/bin/bash`, only when no DEBUG trap is set).

### Tags

Give related exec processes, PTYs, and shell sessions the same optional `tag`.
Tags are safe identifiers (`A–Z`, `a–z`, `0–9`, `.`, `_`, `-`, 1–128 characters,
not `.` or `..`) and cannot change after creation. Session commands inherit their session's
tag; do not set one on individual session commands. Interpreter executions
do not support tags.

```ts
await sandbox.process.start('python -m api_server', { tag: 'job-123' })
await sandbox.process.start({ argv: ['node', 'worker.js'] }, { tag: 'job-123' })
const shell = await sandbox.process.createSession({ cwd: '/tmp', tag: 'job-123' })
await shell.run('nohup sleep 600 &') // inherits job-123

await sandbox.process.list({ tag: 'job-123' })
const killed = await sandbox.process.killAll({ tag: 'job-123' })
// Everything the kill covered has stopped; a start racing the kill may run
// afterwards. The tag can be reused immediately.
```

`process.run()`, `sandbox.exec()`, and `pty.start()` also accept `{ tag }`.
A session created with a tag is itself a tagged process: `killAll()` ends its
shell along with its commands, and the session cannot run more commands.
`killAll()` keeps logs and records and returns the ids of the tagged processes
that were running, or had running descendants, when it began; survivors of
deleted or expired records are killed too but not listed. Its optional
`timeoutSeconds` is in seconds (more than 0 and at most 60, fractions allowed,
default 10). A tag or timeout outside those rules throws `BadRequestError`
before any request. If processes remain, it throws
`ProcessKillIncompleteError`; calling it again is safe.

Linux and Windows support tags, filtering and tag-wide kills. macOS supports
tags and filtering only: `killAll()` throws `UnsupportedOperationError`.

Without process containment, `killAll()` throws `UnsupportedOperationError`
before killing anything. On Linux with containment, `handle.kill()` also
stops detached descendants (`setsid`, `nohup`, double fork), even after the
original process exited:

```ts
const handle = await sandbox.process.start('./start-server.sh') // backgrounds a server, exits
await handle.wait()
await handle.kill() // Linux with process containment: also stops the server
```

### Files

All sandbox filesystem paths are absolute strings starting with `/`; relative
paths are refused locally with `BadRequestError`, and so is `~` (paths are
never expanded: write `/home/<user>/notes.txt`, not `~/notes.txt`). Local upload/download paths
may be relative. Path lists must be arrays of strings, not a bare string.
`writeText()` requires a string; `writeBytes()` and `writeMany()` accept
`ArrayBuffer` and any `ArrayBuffer` view, using only the view's byte range.

A recursive remove or a search over a large tree can take longer than
`requestTimeoutSeconds`. `remove()`, `grep()`, `glob()`, `replace()` and
`chmod()` therefore take a `timeoutSeconds` option that replaces
`requestTimeoutSeconds` for that call. `0`, or a value above 2,147,483.647
(about 24.8 days), means no limit. A negative or non-finite value throws
`BadRequestError` before any request. A timeout ends the call, not the work in
the sandbox.

`readBytes` / `readText`, `writeBytes` / `writeText`, bulk `readMany` / `writeMany`,
`remove()`, `grep()` (file contents) / `glob()` (entry names), `watchDir()` for directory watches, and
`presignedDownloadUrl` / `presignedUploadUrl` for direct transfers. The
platform mints the link; `expiresInSeconds` (default 3600) must be between 1
and `SIGNED_FILE_MAX_TTL_SECONDS` (7 days) — links always expire.
`sandbox.rotateSigningKey()` retires every pre-signed URL minted so far (they
stop working within ~30 s); new URLs use the new key, which is never returned
to the client. Paginated
services (`daytona.v2`, `images`, `snapshots`, `volumes`, `secrets`, `reservations`)
return one page
from `list()` and can lazily drain all pages with `iter()`; `ports.listEndpoints()`
uses `iterEndpoints()`, while non-pageable `ports.list()` and `listContexts()`
stay one-shot. `findByName()` is the explicit exception: it returns all matches. The filesystem's `list()`, `grep()`, `glob()` and `replace()`
return one `ListResult` page (`ListResult<FileInfo>`, `FileSearchResult<FileMatch>`,
`FileSearchResult<string>`, `ListResult<ReplaceResult>`). `grep()` and `glob()`
run as the sandbox user; a `FileSearchResult` is a `ListResult` whose
`skipped` array lists the absolute paths below the root that user cannot read
(not searched; at most 1000); only an unreadable root throws
`FileAccessDeniedError`. `glob()` matches the base name of every entry it
walks, directories and the root included, with `*` and `?` only (no character
classes or braces); `list(path, { depth })` accepts a depth of 1 to 32.
`readText()` decodes strictly as UTF-8 and keeps a leading byte-order mark;
content that is not valid UTF-8 throws `BadRequestError` naming the path (the
decoder's `TypeError` is its `cause`), so read such a file with `readBytes()`. Writes take no `mode`; use `chmod()`.

`move(source, destination, { timeoutSeconds })` moves or renames a file or
directory. `timeoutSeconds` (`0`, or a value above 2,147,483.647 (about 24.8
days), means no limit) replaces `requestTimeoutSeconds` for that call, which a
move to another file system (a copy in the sandbox) can outlast; a negative or
non-finite value throws `BadRequestError` before any request. The SDK does not
retry a move that timed out or failed (only a 401, which the sandbox refuses
before moving anything, is re-sent once with a fresh token), and a timeout ends
the call, not the move: it may still be running, or have finished, so check
the destination before moving again.

`watchDir(path, onEvent, { recursive, onOverflow, onExit })` calls `onEvent`
for each change (a `FilesystemEvent`; `timestampMs` is Unix milliseconds;
`type` is `'create'`, `'write'`, `'remove'`, `'rename'`, `'chmod'` or a kind a
later sandbox adds, passed through as its string).
Callbacks may return promises; they run one at a time and are awaited. A
failing `onEvent` or `onOverflow` ends the watch with that error, which
`exitError` / `waitForExit()` report and `onExit` receives; a failing `onExit`
is ignored. A watch whose stream drops ends with `ConnectionError`. `onExit`
runs exactly once for a watch `watchDir()` returned; a failure before the
watch starts (a refused connection, an HTTP error, a stream that ends before
`start`) rejects `watchDir()` and does not call it. `stop()` resolves once a
callback that is already running, and `onExit`, have finished.

To stop a watch from an event, signal the code that holds the handle and call
`stop()` there; this works in every case. As a shorthand, after a direct
`await watchDir(...)` a callback (or `onExit`) can call `stop()` on the
returned handle itself, and await `waitForExit()` without waiting for itself:
callbacks are held until `watchDir()` has returned its handle. When
`watchDir()`'s promise is not awaited directly (inside `Promise.all`, or
awaited later), the first events can reach the callback before the caller
holds the handle. In runtimes without `AsyncLocalStorage` (browsers), a
callback or `onExit` that stops its own watch after an `await` must not await
that `stop()`.

`writeBytes()`, `writeText()` and `writeMany()` accept `atomic: true` to write via a
temporary file + rename when the sandbox supports it. For `writeBytes()` and
`writeText()` a filesystem that cannot do that rejects with
`AtomicUploadUnsupportedError`; `writeMany()` keeps its partial-success
contract instead — the affected entries appear in the returned `errors` array
as failure messages naming the file and the atomic-rename limitation, while the
rest of the batch is written.

`readBytes()`, `readText()`, `readMany()` and the computer-use recording
`download()` hold the whole response in memory: they take
`{ maxResponseBytes }` to replace the client's cap for one call (`undefined`
or `null` keep the client's configured cap, 1 GiB unless set; `0` means no
limit; any other value, a negative, fractional or oversized number, a
boolean or a string included, is a `BadRequestError`). For large files, or content from a sandbox you don't trust, use `downloadFile()`, which streams to disk
with progress and cancellation (for a recording, pass its `filePath`, not its
id). `downloadFile()` is Node.js-only (a browser build throws
`NotSupportedError`); in a browser, the in-memory reads and a
`presignedDownloadUrl()`, which the browser downloads directly, are the
options.

`readMany(paths)` reads each path once and returns one entry per path, in
`files` or in `errors`, under the path as you passed it (a Windows sandbox's
backslash spelling is mapped back to it); a file that fails while it is sent
is in `errors` only. A response that answers a path that was not asked for,
answers a path twice (other than a file followed by its error), leaves one
out, has a part without a name or with malformed headers, or carries data after
its end throws `BadRequestError`.

`uploadFile(localPath, remotePath, { onProgress, signal, atomic })` and
`downloadFile(remotePath, localPath, { onProgress, signal })` stream directly
between disk and the sandbox instead of buffering the whole file in memory.
They are Node.js-only and throw `NotSupportedError` in browser builds.
An upload `localPath` that is not a regular file (a directory, say), a download
`localPath` that is a directory or a symbolic link to one, and a
`signal` that is not an `AbortSignal` are a `BadRequestError` before the
transfer starts; a missing or unreadable `localPath` raises the file system's
own error.
Downloads write to an exclusive random temp file in the destination directory
and rename it over the destination on success; cancellation or failure removes
that exact temp file. `signal` aborts the transfer with
`TransferCancelledError`. Without `atomic: true` an upload writes the
destination in place, so a cancelled or failed upload can leave it truncated;
use `atomic: true` when readers must see either the old file or the whole new
one.

### Interpreter

`sandbox.runCode()` is the root alias of `interpreter.run()`. Runs without an
explicit context share one per-language interpreter state inside the sandbox,
and that state's `env` is fixed when it is first created (a later run with a
different non-empty `env` throws `UnsupportedOperationError`). Pass `isolated: true`
for a throwaway run or use `createContext({ language, contextId, cwd, env })` /
`connectContext()` / `listContexts()` for an independent named context. Select a
context with `run(code, { context })`: a handle, its `toJSON()` identity (an
`InterpreterContextJSON`) or a context id together with `language`. A context's `run(code, { cwd, timeoutSeconds })`
takes no `env`: set it when the context is created. A context's working
directory is fixed when it is created too: a run's `cwd` sets it only for an
`isolated` run and for the context-free run that starts the language's shared
state; against a context that already exists, a `cwd` other than the context's
own directory throws `UnsupportedOperationError` and the code does not run
(create a context with `createContext({ cwd })` for another directory). `await using ctx = await
sandbox.interpreter.createContext({ language: 'python' })` deletes the context on
scope exit, as `ctx.close()` does. If an explicit named context
vanished, `interpreter.run(..., { context })` / `context.run()` surface the typed
`SessionNotFoundError`; recreate the context yourself and decide what to rerun.
`timeoutSeconds` is enforced client-side (omitted or `0` waits unbounded) and
covers the whole run. Time queued behind another run in the same context
counts: a run whose budget runs out while queued returns a result with
`process.reason` `'timed_out'` without starting. The setup requests (creating
an `isolated` run's throwaway context, then submitting the code) are bounded
by the budget left: one that outlives it throws `ClientTimeoutError`, and an
isolated run whose context creation used up the budget throws
`RequestTimeoutError` without running the code (both 408, `REQUEST_TIMEOUT`;
the throwaway context is deleted, best effort, either way). When the budget
runs out during the run, the SDK interrupts the kernel (like ^C) and waits up
to about 15 more seconds for the run to stop before returning the interrupted
result, so a run can take up to about 15 seconds longer than `timeoutSeconds`
(up to about 25 when an older sandbox cannot take the interrupt at once and the
SDK keeps retrying it). A run already submitted to the sandbox but interrupted
before it reached its kernel (the kernel still starting, or the run waiting in
the sandbox behind a run from another client) ends at once with `process.reason` `'signaled'` and does
not run; a TypeScript or JavaScript kernel that ignores the interrupt for 10
seconds is killed, and the run normally ends `'signaled'` with the kernel's
state lost (it can still return `'timed_out'` when the sandbox is slow to clean
up the killed kernel).
`interpreter.run()`, `runCode()` and `context.run()` also
take a `signal`
(an `AbortSignal`): aborting it closes the request in flight and rejects with
the cancellation error (499, `REQUEST_CANCELLED`, see
[Processes](#processes)), without interrupting the kernel, so code that started
keeps running there. A run waiting behind another in the same context leaves
the queue without starting; an isolated run still tries to delete its context
before it rejects (as after any failed run, a failed delete is not reported,
so the context can remain); and once `timeoutSeconds` has expired, the SDK's interrupt request
finishes before the call rejects. Use `timeoutSeconds` to have the SDK
interrupt the code. Results are split into
`results[]`, `logs{stdout,stderr}`, `error`, and `process`. That rich result
shape comes from the interpreter run path itself; reconnecting a serialized
code-process handle later does not recreate it.
Each rich output (a plot, an HTML table, a large `execute_result`) is one
entry of `results`, up to 32 MiB; a larger one is left out and reported like
the outputs below. One whose log was cut short (a run that
timed out before its whole log was read, or a log the sandbox no longer holds
from the start) cannot be decoded: it is left out of `results` and reported as
a process warning (`DAYTONA_INTERPRETER_OUTPUT_DROPPED`) where the runtime
has `process.emitWarning`. When the sandbox no longer holds the start of the
log, the outputs after the lost part are kept.

In a Linux sandbox, GPU sandboxes included, the first run of a language starts
its kernel in about two seconds and needs no network access: the platform
provides `ipykernel` and Deno. What remains for the image:

- Python code needs Python in the image.
- The platform's Deno needs glibc, so TypeScript and JavaScript on a
  musl-based image (such as Alpine) need a `deno` built for it on the image's
  `PATH`.
- A Python the platform's `ipykernel` does not cover installs `ipykernel` from
  PyPI (`pypi.org`, `files.pythonhosted.org`) on its first run, so a sandbox
  whose network policy blocks those hosts needs those domains in
  `allowDomains`. That is any Python other than CPython 3.9 to 3.14 on glibc or
  3.11 to 3.13 on musl, a free-threaded build, and a Python on an image with
  glibc older than 2.26.

A macOS sandbox still installs the kernel on the first run of a language,
which takes a few seconds longer: Python installs `ipykernel` from PyPI
(`pypi.org`, `files.pythonhosted.org`) unless the image's Python already has it
and its `venv` module, and TypeScript / JavaScript download Deno from
`dl.deno.land` unless `deno` is on the image's `PATH`. A macOS sandbox whose
network policy blocks those hosts needs an image whose Python has `ipykernel`
and `venv` and that has `deno` on its `PATH`, or those domains in
`allowDomains`.

When the kernel cannot be installed or started, the code does not run and
`runCode()` throws `KernelUnavailableError` with the sandbox's setup
diagnostic:

```ts
import { KernelUnavailableError } from '@daytona/sdk/v2'

try {
  await sandbox.runCode('console.log(1)', { language: 'typescript' })
} catch (error) {
  if (!(error instanceof KernelUnavailableError)) throw error
  console.error(error.message) // ... the platform's deno needs glibc ...
}
```

A kernel that stops during a run returns the output produced so far with
`result.process.reason === 'lost'`; its state is gone. Context-free runs start
a new kernel on the next run. An explicit context has ended: every later run in
it, including one already waiting behind the lost run, throws
`SessionEndedError` (410, `SESSION_ENDED`) until you delete the context and
create it again:

```ts
import { SessionEndedError } from '@daytona/sdk/v2'

try {
  await context.run('console.log(state)')
} catch (error) {
  if (!(error instanceof SessionEndedError)) throw error
  await context.close()
  context = await sandbox.interpreter.createContext({ language: 'typescript' })
}
```

### Git

`add()`, `restore()` and `reset({ files })` require an array of string
pathspecs, not a bare string. Repository paths and pathspecs may remain relative;
the filesystem's absolute-path rule does not apply to git.

`clone()`, `pull()` and `push()` use a dedicated **30-minute** remote-operation
deadline by default, and each accepts a per-call `timeoutSeconds` override:
one total deadline for the whole request, not each read (`0` means no limit,
as for every timeout).

`git.clone(url, { path, branch, commitId, depth, insecureSkipTls, username,
password })` adds optional shallow-clone depth and per-call TLS verification
skipping. `git.pull(path, { username, password, branch, remote })` and
`git.push(path, { username, password, branch, remote, setUpstream })` forward
the additional remote/branch controls to the sandbox.

`git.commit(path, message, { author, email, allowEmpty })` forwards
`allowEmpty: true` when you need an empty commit. `status()` returns a
`GitStatus`; `history()`, `listRemotes()` and `listBranches()` return one
`ListResult` page of `GitCommit`, `GitRemote` and branch-name items.
`deleteBranch(path, name)` is a safe deletion: an unmerged branch throws
`ConflictError`; pass `{ force: true }` to delete it anyway. Expected git
failures throw typed errors: `GitAuthFailedError` (401),
`GitRepoNotFoundError` and `GitBranchNotFoundError` (404),
`GitBranchExistsError` (409), and `ConflictError` for an unmerged branch, a
checked-out branch or a checkout that would overwrite local changes.

The other operations: `init(path, { bare, initialBranch })`,
`addRemote(path, name, url)`, `reset(path, { mode, target, files })` (`mode`
is one of `mixed`, the default, `soft`, `hard`, `merge` or `keep`),
`restore(path, files, { staged, worktree, source })`, and
`getConfig(key, { path, scope })` / `setConfig(key, value, { path, scope })`
(`scope` defaults to `'global'`). `history()` returns the whole log, newest
first, in one page; there is no paging.

`pull()` is fast-forward only: when the histories have diverged it fails
instead of merging. With neither `branch` nor `remote` it pulls the
checked-out branch's configured upstream; otherwise it pulls the checked-out
branch from `remote` (default `origin`), and `branch` must name the
checked-out branch, else `BadRequestError`. `push()` pushes `branch` (default:
the checked-out branch) to `remote` (default `origin`). `remote` names a
remote configured in the repository (see `listRemotes()` / `addRemote()`),
not a URL. The SDK sends `username`
and `password` as given, but the sandbox uses credentials only as a pair: with
just one of them the git operation runs without credentials.

`clone()`, `pull()` and `push()` also take a `signal` (an `AbortSignal`):
aborting it closes the request and rejects with the cancellation error (499,
`REQUEST_CANCELLED`, see [Processes](#processes)), and an already aborted
signal sends no request.

A timeout or an abort ends the SDK's wait, not the operation in the sandbox: a clone that
times out can keep running and leave its destination directory behind, and a
retry into the same path then fails because the destination is not empty.
Clone into a new path, or remove the old one first.

### Sandbox MCP for agent frameworks

Most interactive clients should use the Daytona MCP. The Sandbox MCP is for
code that gives an agent access to one sandbox:

```ts
const endpoint = await sandbox.mcp.endpoint({ ttlSeconds: 900 })
// Give these directly to your framework's Streamable HTTP MCP client:
const connection = {
  url: endpoint.url,
  headers: endpoint.headers,
}
const timeoutSeconds = endpoint.recommendedTimeoutSeconds // 660
const requireApprovalFor = [
  'sandbox_exec',
  'sandbox_process_kill',
  'sandbox_write_file',
  'sandbox_edit_file',
]
```

Configure the framework to use `connection`, a 660-second call timeout, and
approval for **every** tool in `requireApprovalFor`. Tool annotations alone
do not enforce approval; unattended agents may deliberately relax this policy.
For `sandbox_exec` or `sandbox_process_logs` waits longer than 45 seconds, also
send an MCP progress token (`_meta.progressToken`) with the tool call and set
`wait_seconds` to the desired wait, at most 600. Without a progress token, the
server keeps its 45-second call deadline regardless of the client's timeout.
A longer client timeout does not force the server to wait longer: long commands
can return a `process_id` to read or stop later. Frameworks must namespace
tools when connecting several sandboxes, because their tool names match.

The immutable endpoint contains `url`, bearer `headers`, RFC 3339 `expiresAt`,
and `recommendedTimeoutSeconds`. `console.log` and `util.inspect` redact the
headers; JSON serialization keeps them, so a client configuration built from
the endpoint carries the bearer. Keep them private and never log the JSON.
Call `endpoint()` again before `expiresAt` for longer runs; there is no automatic
renewal. `ttlSeconds` must be a positive whole number at most 3600; omission
uses the deployment's default. Revoking the parent API key does not immediately
revoke a bearer already issued: it remains usable until its expiry.

The helper grants eight tools:
`sandbox_exec`, `sandbox_process_list`, `sandbox_process_logs`,
`sandbox_process_kill`, `sandbox_read_file`, `sandbox_write_file`,
`sandbox_edit_file`, and `sandbox_list_files`. It cannot mint preview, upload,
or download links; your backend creates those with its own credentials.
For narrower access, mint the token with `sandbox.createAccessToken()`
(options type `CreateAccessTokenOptions`, exported from `@daytona/sdk/v2`),
naming the operations and an empty `ports`: omitted `ports` grants every
private-preview port.

```ts
// The four file tools only, with no private-preview access.
const { accessToken } = await sandbox.createAccessToken({ operations: ['toolbox:fs'], ports: [] })
// Execution and the three process tools: operations: ['toolbox:exec'], ports: []
```

Connect with the `url` of an endpoint from `sandbox.mcp.endpoint()` and the
narrower token as the bearer (`Authorization: Bearer <accessToken>`), in place
of the endpoint's headers. The URL does not depend on the token, so mint that
endpoint with a short `ttlSeconds`: its own broader token goes unused. The
narrower token lives for the `ttlSeconds` you give `createAccessToken()` (the
deployment default when omitted).

Always name the operations, never omit them or grant bare `toolbox` for
MCP: older platforms must refuse rather than forward the connection.
File-only access is not an isolation boundary inside the guest: an agent can
write a script another process later runs.

Endpoint creation mints credentials only; it neither probes availability nor
resumes the sandbox. Resume a paused sandbox with your backend's credentials
before handing it to an agent, or enable wake-on-request where supported.
Organization regions use their regional endpoint. Sandbox MCP must be enabled
on the deployment; otherwise connecting can return 403 or 404.
Updating this SDK alone cannot enable it.

### Ports, computer use

`ports` owns both listener discovery and preview exposure:
`list()`, `isInUse(port)`, `expose(port, { public })`,
`previewLink(port)`,
`signedPreviewLink(port, { expiresInSeconds })`,
`expireSignedPreviewLinks()` (expires every signed preview link of the
sandbox, on every port), paginated `listEndpoints(options)`, and
`iterEndpoints(options)`. The sandbox daemon's ports 2280, 2281 and 22220 are
never preview ports: `expose()`, `previewLink()`, `signedPreviewLink()` and
`createAccessToken({ ports })` refuse them with `BadRequestError` before any
request.

A visibility change takes effect immediately on event delivery; at most 30 s
if an event is missed.
To skip the preview warning page when a headless browser opens a preview URL,
send `{ [PREVIEW_WARNING_SKIP_HEADER]: PREVIEW_WARNING_SKIP_HEADER_VALUE }` (both
exported from `@daytona/sdk/v2`) with its requests.

Which preview helper to use:

| You want | Call | The URL |
|---|---|---|
| A URL that opens without any credential | `expose(port, { public: true })` | `endpoint.url`; anyone who has it can open it, until the port is made private again, `unexpose(port)` removes it, or the sandbox is deleted |
| A private URL your own code calls | `previewLink(port)` | `link.url`, with `link.token` sent in the `X-Daytona-Preview-Token` header |
| A private URL for a browser or tool that cannot set headers | `signedPreviewLink(port, { expiresInSeconds })` | `link.url` carries a token in its hostname; anyone who holds it can open the port until `link.expiresAt` (60 s by default) or until `expireSignedPreviewLinks()` is called |

```ts
const endpoint = await sandbox.ports.expose(8080, { public: true })
console.log(endpoint.url) // opens without any credential

const link = await sandbox.ports.signedPreviewLink(8080, { expiresInSeconds: 3600 })
console.log(link.url) // private: the URL carries a token, valid until link.expiresAt
```

A signed link is not credential-free: the URL is the credential. Ports are
private by default, and `previewLink()` returns an empty token only for a port
that is already public.

`computerUse` needs a sandbox where desktop automation is available (an image
with a desktop, where the platform offers it); elsewhere its calls throw
`AddonUnavailableError` (503, `ADDON_UNAVAILABLE`). The
[computer-use example](https://github.com/daytona/clients/blob/main/examples/typescript/computer-use/index.ts)
starts a desktop, drives it and records it.
`computerUse` stays lifecycle-flat (`status()`, `start()`, `stop()`, `restart()`) and
splits actions into `service`, `mouse`, `keyboard`, `screen`, `display`,
`a11y` and `recording`. An app that reaches the sandbox through its own
transport can decode a status response with `parseComputerUseStatus(body)`
(from `@daytona/sdk/v2`), which returns what `status()` returns for the same
body. `body` is the decoded JSON value (`await response.json()`), not the
response text. `screen.screenshot()` captures the whole screen or a
`region`; any of `format`, `quality` or `scale` returns a compressed image.
`a11y.tree({ scope: 'focused' })` returns at most 256 levels below the root (`maxDepth`, an
integer from 0 to 256, default 256); a deeper UI comes back cut at that depth
with `truncated` set.
`mouse.down()` / `mouse.up()` and `keyboard.down({ key })` / `keyboard.up({ key })`
hold a button or key across calls until it is released or the desktop stops
or restarts; release in a `finally` block so a failed step cannot leave it
held. `mouse.click()` takes `clicks` (1 to 10) and `modifiers`, `mouse.drag()`
and `mouse.scroll()` take `modifiers`, and `mouse.scroll()` also scrolls
`left` / `right`.

`recording.stop()`, `get()` and `list()` also return recordings that did not
produce a usable file, so check before using one. A recording is final once
`endTime` is set (`stop()` always returns a final one); until then it is live,
whatever its `status` (`duration_limit_reached` and `size_limit_reached` are
also reported while a limit-ended recording is being finalized). A final
`completed`, `duration_limit_reached` or `size_limit_reached` recording has a
file at `filePath`; `failed` (the capture ended on its own or produced no
usable output) has none, and `interrupted` (the encoder had to be killed) may
be partial. The vocabulary is open; treat any other value as not usable. `recording.start()` throws
`DesktopNotReadyError` (409) while the desktop is not ready.

```ts
const rec = await sandbox.computerUse.recording.start({ label: 'demo' })
// ... drive the desktop ...
const done = await sandbox.computerUse.recording.stop({ id: rec.id })
if (['completed', 'duration_limit_reached', 'size_limit_reached'].includes(done.status)) {
  await sandbox.fs.downloadFile(done.filePath, 'demo.mp4')
} else {
  console.log(`recording ${done.id} ended ${done.status}`)
}
```

### Docker

Docker Engine starts automatically in sandboxes whose image ships it; there
is no create option. `sandbox.docker.status()` returns its state (`ready`,
`starting`, `failed`, `not_present`, `disabled`, `unmanaged`, `deferred` or
`unsupported`), who owns it, a `reason`, and the `processId` whose logs hold
Docker's output. `sandbox.docker.waitUntilReady({ timeoutSeconds })` polls until the
state is `ready` and resolves with the status. It throws `DockerNotReadyError`
(`error.status`) as soon as Docker settles in a state that cannot become
`ready` (`failed`, `not_present`, `disabled`, `unmanaged` or `unsupported`;
it decides on the state alone, so every `deferred` status keeps polling), and
`DockerWaitTimeoutError` when the budget **(seconds, default 60)**
runs out while Docker is still `starting` or `deferred`, or a status request
is still unanswered at the deadline. `timeoutSeconds: 0`, or a value above about
24.8 days, waits without a deadline. A
Docker failure never makes the sandbox itself unusable.

Set `DAYTONA_DOCKER_START` in the sandbox env to choose how Docker starts:
`auto` (default; start the image's `dockerd` when it ships one), `entrypoint`
(the image's own entrypoint starts Docker) or
`off` (the platform does not start Docker: the state is `disabled`, or
`unmanaged` with owner `entrypoint` when the image's own entrypoint starts it
anyway). If Docker status is unavailable,
`status()` and `waitUntilReady()` throw `NotFoundError` (404).

Some environment variable names are reserved for the platform, among them
every `DAYTONA_*` name other than `DAYTONA_API_URL`, `DAYTONA_OTEL_ENDPOINT`
and `DAYTONA_DOCKER_START` (`DAYTONA_SANDBOX_TOKEN` included). A sandbox `env`
that sets a reserved name fails the create with `BadRequestError` (400) naming
the key. The SDK itself refuses, before any request, a name that is empty or
contains `=`, NUL, CR, LF or a lone surrogate and a value that contains NUL or
a lone surrogate, in
`create*({ env })` and `updateEnv()` alike. `updateEnv()` refuses reserved `DAYTONA_*` names in the keys it sets or
unsets too (`DAYTONA_SANDBOX_ID`, for one), by the sandbox's own list, which
differs from the create's: it accepts `DAYTONA_SANDBOX_TOKEN`, for one.
Code in the sandbox can read these variables, so pass credentials for HTTPS
APIs as [secrets](#secrets) rather than `env`.

### Telemetry from code in a sandbox

A Linux sandbox exports its own OpenTelemetry signals with no setup: a span for
each request into the sandbox (file, process and git calls, for example), the
output of its processes as log records, and CPU, memory and disk metrics.
They are what your organization receives when it forwards sandbox telemetry
to its own OpenTelemetry endpoint.

Code you run in the sandbox does not export by itself: a current sandbox
sets no `OTEL_EXPORTER_OTLP_*` variable for it (older sandboxes can, see the
last point below). `DAYTONA_OTEL_ENDPOINT`, which every
process in the sandbox sees, is the sandbox's endpoint for OpenTelemetry
data. To send a program's own traces, logs and metrics there, opt in for
that program by pointing its OpenTelemetry SDK at it:

```ts
await sandbox.exec(
  'OTEL_EXPORTER_OTLP_ENDPOINT="$DAYTONA_OTEL_ENDPOINT" ' +
    'OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf node app.js',
)
```

- The endpoint accepts OTLP over HTTP with uncompressed protobuf bodies only:
  no gRPC, no JSON, no gzip. Turn compression off if your exporter is
  configured to compress (`OTEL_EXPORTER_OTLP_COMPRESSION=none`).
- What your program exports travels with the sandbox's own signals, so
  organization telemetry forwarding (set up for the organization in the
  Daytona dashboard's settings) delivers it too. The platform labels
  everything it receives with the sandbox and its organization, replacing
  the service name and any sandbox or organization identity your program
  sets.
- When `DAYTONA_OTEL_ENDPOINT` is unset or empty, a current sandbox exports
  no telemetry and there is nothing to opt into. macOS sandboxes never set it
  and export no telemetry.
- Sandboxes used to get `OTEL_EXPORTER_OTLP_ENDPOINT` and
  `OTEL_EXPORTER_OTLP_PROTOCOL` set for every process, and a sandbox whose
  memory state predates that change can still set them: one booted before
  it, one resumed from a pause taken before it, or one created (`createFromSnapshot()`)
  or forked from a memory snapshot captured before it. Check with `env` in
  the sandbox. A program you opt in sets both variables itself, as above, so
  it is unaffected; to keep another program from exporting, unset them for
  it (`env -u OTEL_EXPORTER_OTLP_ENDPOINT -u OTEL_EXPORTER_OTLP_PROTOCOL …`).
  Booting the sandbox fresh, by stopping and starting it or with
  `restart()`, or capturing the snapshot again, should leave them unset; check
  with `env` afterwards.

This is separate from `otelEnabled`, which traces the SDK's own requests in
your application (for the `v2` client, through the tracer provider your application
configures); it has no effect on code running in the sandbox.

### Persistent Linux sandboxes

Pass `persistent: true` to `daytona.v2.create()` or `createFromBuild()` to
preserve a Linux sandbox. `stop()` / `start()` keep its disk but boot fresh
processes; `pause()` / `resume()` also preserve memory and running processes.
`start()` on a paused sandbox cold boots from disk, discarding its saved memory
and running processes; call `resume()` to preserve them.
These verbs and Linux `fork()` require persistence.
Sandboxes with attached volumes cannot pause or fork.
When neither a per-create policy nor a project lifecycle default overrides it,
a persistent Linux sandbox has
a 300-second lifetime timeout (`timeoutSeconds: 300`) whose action is pause;
this is not an idle timeout.

Lifecycle policies accept `delete` everywhere, `stop` on persistent sandboxes
except GPU, and `pause` on persistent Linux and Windows sandboxes (on Windows, where pause is
enabled for the organization). A policy deadline
(`timeoutAt`, `idleTimeoutAt`) is the earliest time its action runs, not an
exact time: the platform acts shortly after it passes. For example:

```ts
const saved = await daytona.v2.create('python', {
  persistent: true,
  lifecyclePolicy: { timeoutSeconds: 600, onTimeout: 'pause' },
})
await saved.pause()
await saved.resume()
```

`createFromSnapshot()` inherits persistence from the snapshot; it does not
accept a `persistent` option.

Set `lifecyclePolicy: { wakeOnRequest: true }` when creating persistent Linux
sandboxes (including snapshot restores), or use
`await sandbox.updateLifecyclePolicy({ wakeOnRequest: true })`. Authenticated
toolbox, SSH and private-preview requests then start stopped sandboxes or resume paused
ones, waiting up to about 60 seconds. If waking is still in progress,
`SandboxWakingError` (`SANDBOX_WAKING`, 503) means retry the same request;
ordinary toolbox calls are **not automatically retried**. A failed start raises
`SandboxStartFailedError` (`SANDBOX_START_FAILED`, 409). `false` disables waking
and is accepted for every class; `true` requires persistent Linux.
Read the observed value on `sandbox.lifecyclePolicy?.wakeOnRequest`
(`lifecyclePolicy` is `undefined` when the handle has no policy);
`sandbox.toJSON()` carries it in the `SandboxHandleJSON`'s
`SandboxLifecycleJSON` (both exported from `@daytona/sdk/v2`).

### Restarting a sandbox

`sandbox.restart({ timeoutSeconds })` (or
`daytona.v2.restart(sandboxOrId, { timeoutSeconds })`) stops a running
persistent Linux or Windows sandbox, keeping its disk (not its running
processes or memory), starts it again and waits until it is `started`.
`timeoutSeconds` is the wait budget, counted from the
restart's acceptance: 60 by default, and `0` (or a value above about 24.8
days) waits with no deadline; there is no option to return without waiting.
The start after the stop waits for capacity like any start (see
[Queued starts](#queued-starts-start-resume-restart)): `queueTimeoutSeconds`
bounds it, a start no runner took in time throws `QueueTimeoutError`
(`operation: 'restart'`) with the sandbox `stopped`, and `stop()` cancels it.
When the API answers the restart with a `version`, each step below ignores
every observation from before the restart (so a `started` the first step sees
is the restarted sandbox), a sandbox at rest with the start still pending
keeps a step waiting, and one at rest with the start over ends the wait.
How the wait ends:

- A GPU sandbox that runs in a virtual machine reboots in place instead,
  keeping its GPUs, address and disk (not its running processes or memory).
  The API answers the restart with `running`, and the sandbox stays `started`
  throughout, so the wait does not look for a state change: it asks the
  sandbox's toolbox for its version, at most every half second, until it
  answers (the rebooted guest is up; its own setup, such as the sandbox user
  and environment, may still be finishing for a moment). A failure in transit (no response, a
  client timeout, HTTP 429 other than `LIMIT_EXCEEDED`, a 5xx other than
  501) is asked again with back-off within the budget, and the timeout then
  carries the last failure as its `cause`. A toolbox that answers that the
  sandbox is not running (`SandboxNotRunningError`) or that it failed to
  start (`SandboxStartFailedError`, the answer after a reboot that failed) is
  checked with one read of the sandbox: a state other than `started` (a
  reboot that failed leaves it `error`) throws `SandboxTerminalStateError`
  with the sandbox's reason, else the toolbox's error is thrown. A read
  older than the restart's answer (below its `version`) or than one the
  handle already took (below the highest version it has seen) decides
  nothing and is not taken: the toolbox is asked again within the budget, and the
  timeout then carries the toolbox's answer as its `cause`. Any other
  failure is thrown at once.
- An answer without a `status` string throws `BadRequestError` (source `SDK`) before
  any wait: it does not say which restart was accepted.
- For a stop and a start, it counts `started` only after it has seen the sandbox leave it
  (`stopping`, `stopped` or a start state), so the `started` before the
  restart never ends it.
- Each step waits as [How waits work](#how-waits-work) describes; a target
  state the events stream already held when a step began (possibly from
  before the restart) counts only once a fresh snapshot shows it (a live
  event reporting it decides at once), and a held terminal state is
  confirmed by a read like any other.
- Reaching `error`, `destroying` or `destroyed` throws `SandboxTerminalStateError`; so does a
  return to `stopped` or `paused` once the wait has seen the start begin.
- The wait runs out (`RequestTimeoutError`) when the start after the stop is
  refused, or fails before the wait sees it begin, and the sandbox stays
  `stopped` (the reason is in `error`), and when the sandbox stops and starts
  again between two of the wait's observations (reads or events). Reads are
  not always in order: a read that shows a start state before the stop can
  let the `started` before the restart end the wait.
- Refusals: a macOS sandbox, or a GPU sandbox that does not run in a virtual
  machine, throws `NotSupportedForClassError`, a sandbox that is not
  persistent, not running or already restarting `ConflictError`, a suspended
  organization `OrgSuspendedError`, and a project at its monthly budget
  `ProjectBudgetExceededError`. `ServiceUnavailableError` (503) means the
  platform could not start the restart or, for a GPU sandbox, that a restart
  is still under way: check the sandbox (its toolbox answers again once the
  reboot is done) before retrying, since a retry reboots it again.

### Waiting for lifecycle states

Use `sandbox.wait({ until: 'started', timeoutSeconds: 120 })` to wait for a
public lifecycle state. `until` also accepts an array of states. The default
is `started`, with a 60-second budget; `timeoutSeconds: 0`, or a value above
about 24.8 days (the timer maximum), waits without a deadline. Timeout throws `RequestTimeoutError`; a terminal state reached
first throws `SandboxTerminalStateError`, with the observed public state as
`error.state` and the wire status as `error.rawState`. When the server explains
that state, the explanation is `error.reason` and ends the error message.
`error.sandboxId` identifies the sandbox for every operation, including a
failed create, so it can be retrieved or deleted.
`error.operation` names the call that failed (`'create'`, `'start'`, `'stop'`,
`'pause'`, `'resume'`, `'restart'`, `'delete'` or `'wait'`), and the message
reads `pause did not complete: sandbox <id> is started`.

#### How waits work

Every sandbox wait (`wait()`, the lifecycle methods, and the waits of
`create*()` and `fork()`) follows these rules; the rest of this README points here.

- **A target state** the sandbox events stream reports ends the wait with no
  further request. When `start()`, `resume()`, `create*()` or `fork()` sees a sandbox reach
  `started`, and the handle knows the sandbox is macOS when that target
  arrives, it then reads it
  once, while budget remains, for its boot mode and reservation (a fork
  that ends `paused` or `stopped` is not read, nor is any target of `wait()`; `start()` or `resume()` on a handle built
  from an id alone knows the class only when a read during the wait reported it). That read can
  change the outcome: when it shows another state, a terminal state no lag
  can show (`destroyed`, `error`, or `destroying`) throws
  `SandboxTerminalStateError`, and any other state (a read behind the event, or a later
  transition) keeps the wait polling under the same budget. When the read
  fails, the observed success stands, unless the client was closed.
- **A terminal state that is not the target** (`error`, `destroying`,
  `destroyed`, or the state an operation fails on, such as `started` for a
  pause or `stopped` for a resume), whether the stream reports it live or
  already held it when the wait began, is provisional until the platform
  commits it. One read of the sandbox, made while budget remains and shared
  by every wait on that sandbox in the client that follows the same stream
  (a sandbox that moves to another stream is confirmed there again; a wait
  that joins a read already sent is decided by its answer, unless it
  outlives the bound that read went out with and that bound cuts it short:
  then it reads again under its own budget), confirms it,
  and that read decides, for each wait by its own targets: a target ends the
  wait, a terminal state no lag can
  show (or the reported one again) throws `SandboxTerminalStateError` with the
  read's state and reason, and any other state refutes the report, so the
  wait stays on the stream and frames repeating that report decide nothing, for any wait on the sandbox (also one whose target that state is, which judges the read instead).
  While the stream keeps repeating a refuted report, it is read again on a
  back-off of 2 s, 4 s, 8 s and 16 s, then every 30 s (each lengthened by a
  random 0–20%, never shortened, one draw shared by every sandbox read together (by the requests of one collection window), so those at the same step fall due together and are read together again; counted from when the last read's answer arrived), shared and batched the same way as the
  first read: a read can predate the platform's commit, and
  the commit of a status the stream already shows sends nothing new. The
  re-reads stop when the stream applies a frame at least as new as the
  report with another wire status, or with the same status and a higher
  version (`failed@8` after `failed@7` ends them too, and is confirmed
  afresh), a read decides, or the last wait the report would end
  or fail ends (the stream decides the others); a wait the report would end
  or fail that starts while it still repeats starts them again.
  When there is no budget left for the confirming read, or the read fails
  with any other SDK error, a wait the report would fail ends with
  `SandboxTerminalStateError` for the reported state. A wait whose target
  is the reported state (it joined a repeat of a refuted report) is never
  ended by the report: a failed read decides nothing for it, and it goes
  on to its own deadline. Some failures of the read end waits with their
  own error instead: refused credentials (`AuthenticationError`,
  `ForbiddenError`) and a closed client (`ClientClosedError`) end the waits
  reading through that client (the others read again through theirs); a
  missing sandbox (`NotFoundError`, except after a reported `destroyed`,
  which it confirms), a response that breaks the API contract
  (`BadRequestError`) and an unexpected error that is not an SDK error,
  thrown as it is, end every wait on the report. Waits take no cancellation signal, so only a
  closed client ends one early. `create*()` and `fork()` handle wait failures
  as described below. A wait
  whose target is `destroyed` (`delete()`) ends on a reported `destroyed`
  with no read, and `destroying` is not terminal for it.
  Confirming reads that fall due within 20 ms of each other for sandboxes on
  one stream (first reads and re-reads alike) go out together as one
  `GET /sandboxes/batch-wait` that is not held, up to 200 sandboxes and
  11,000 bytes of URL-encoded ids per request, each id counted with its
  3-byte `%2C` separator, under the API's 12,288-byte query limit (so fewer
  long ids share one);
  a lone one stays a plain `GET /sandboxes/{id}`, and so does the next read
  of a sandbox whose batched item could not decide a wake-fenced wait on it
  (below). A batched answer
  decides each sandbox as its plain read would. A sandbox it omits is
  missing only when the answer covered every region and carried no item the
  client could not match (the same rule as the batched reads below: an item
  naming no sandbox or no known one, or an item the request did not ask for
  while one of its ids is a spelling the client cannot match); otherwise
  the read is not had.
- **A sandbox the stream does not know**: when the stream answers that it
  has never seen the sandbox (a not-found with `was_known=false`, for
  example right after a create, before the sandbox is visible to it) and the
  client has not seen it on the stream either, the wait keeps waiting: it
  reads the sandbox in batches, as below, instead of failing. Any not-found
  from a stream the client chose for that sandbox from an earlier API
  response, rather than by its region, is not taken as an answer, whatever
  `was_known` says, for every sandbox of that region on that stream: the
  client forgets that stream for the region (until a later API response
  names it again) and asks once more about all of them, together, on the
  stream of the region; sandboxes of other regions on the same stream stay
  on it. Otherwise a not-found for a sandbox
  the stream knew (`was_known=true`), or one the client has already seen a
  snapshot or event of, is final: the wait ends with
  `NotFoundError` (for `delete()`, done, the handle then `destroyed`).
- **A target state the stream already held** when the wait began ends the
  wait as it is (a macOS sandbox those calls see reach started is still
  read once for its boot mode and reservation, as above), except in
  `start()`'s wait and the steps of `restart()`: there a held target counts only
  once a fresh snapshot from the stream confirms it, since it may be from
  before the start or restart (a live event
  reporting the target, a new transition, decides at once). A held state that
  repeats a report a confirming read refuted decides nothing, for any wait:
  the new wait is judged by that read instead.
- **A spent budget** throws `RequestTimeoutError`, except while a terminal report is
  still unconfirmed: then the wait ends with that reported state
  (`SandboxTerminalStateError`). The handle keeps the last state it was told.
- **The final check:** with min(15 s, a quarter of the budget) left (±10%),
  a bounded wait whose sandbox's stream is deciding it asks the stream for a
  fresh snapshot of its sandbox. A wait read in batches then (events off, or
  no working stream, as below) has no final check: its batched reads already
  read the sandbox. If
  that sandbox's own answer (a snapshot, or a not-found) does not arrive
  within min(10 s, half the budget then left), counted from when that request
  went out, or the stream refuses the request (`LIMIT`), or the request
  cannot go out within that same time counted from when it was asked for
  while the stream has no open connection (it dropped and its reconnect
  hangs; checked then, and again when a connection closes later with the
  request still unsent), the sandbox is read once, as it is now, in a batch;
  other sandboxes' frames and pongs do not count, and neither does a
  snapshot repeating a refuted report. While a connection is open, a
  request the client itself holds back (its subscribe budget) is waited
  for, and the time for its answer counts from when it goes out: an open,
  answering stream makes no read. A request that must go out sooner than
  the client's 50 ms batching delay goes out at once, unless the client
  flushed its subscribes on that stream less than 50 ms ago: then it goes
  with the next flush. The client starts at most one subscribe flush every
  50 ms on each stream; a flush sends its subscribes and its unsubscribes
  in frames of at most 1,000 ids and 65,536 bytes, and one held back by the
  subscribe budget goes out right after the one before it. In every load
  measured with sandbox ids up to 87 characters, no frame was refused by
  the server's frame bucket (longer ids split a flush into more frames).
  That read
  is never
  retried: a transient
  failure leaves the wait to time out with it as the cause, and so does an
  answer that could not cover every region; any other failure ends the wait
  with that error.
- **A silent or dropped stream** is pinged after 5 s of silence and replaced
  when no frame follows within 10 s; its waits stay registered and are
  resubscribed on the new stream. Whenever the next connect is more than 1 s
  away (a retry hint, a rate-limited ticket or socket, or the reconnect
  back-off), the waits
  are read in batches meanwhile, as below, until the new stream's first
  frame. A stream refused with 429 (its ticket or its socket) is no failed
  connect: it is tried again after the larger of the server's retry hint
  lengthened by up to 20% and the reconnect back-off, which starts over
  only once a stream opens. The count of failed connects in a row (three
  of them select the batched reads below) starts over only on a stream's
  first frame, not when it opens: a stream that opens and then sends
  nothing still counts as a failed connect.
- **With no working stream** (events off, a stream ticket refused with 404,
  or with 501 `WORKLOAD_PLANE_ELSEWHERE`; any other 501 is a failed connect
  and is retried; or three failed connects in a row, after which the stream
  is tried again 60–72 s later, or after the server's retry hint when that
  is longer), that stream's waits (every wait, with events off) are read
  together, while other streams keep their own state and keep deciding
  their waits; up to 200 sandboxes and 11,000 bytes of URL-encoded ids per
  request, each id counted with its 3-byte `%2C` separator, under the API's
  12,288-byte query limit (so fewer long ids share one), every 1–2 s, timed from when each request goes out (each
  interval lengthened by up to 20%, never shortened), separately per event endpoint and kind of wait. A wait for one
  target state holds its request up to 30 s for it; a request answered only
  after the next one was due (one held for its whole 30 s, say) is followed
  after that interval's lengthening, counted from its answer (at most
  0.4 s), every renewal included, so clients refused together do not renew
  their requests at one instant; a wait for several target
  states is read with requests that are not held. A wait that starts while
  such a request is on the wire makes the client re-issue it with the new
  wait included (1 s, lengthened by 0–20%, after the request on the wire
  went out),
  except when that request already carries the wait's sandbox, has gone
  out, and its hold ends within the wait's budget: then the wait takes that
  request's answer, with no re-issue. `start()`'s wait, a step of `restart()`, and a wait that
  fails on a state the sandbox was in before the call (such as `started`
  for a pause or `stopped` for a resume), never take such an answer, since
  it may predate their own operation: they re-issue as above. Nor does the
  final check's one read, which reads the sandbox as it is after its
  re-subscribe went unanswered. Such
  a read decides at once. The handle takes the state from it; every other
  field the answer carries with a value replaces the handle's, while a field
  it omits or sends as null keeps the handle's (these answers carry no
  labels, lifecycle policy, spot, run timestamps, macOS boot mode or
  reservation). The error message is the exception: an explicit null
  clears the handle's, as a stream report without one does (the API sends
  null when no failure is recorded), while an answer that omits the field
  keeps the handle's. An answer item that breaks the contract fails only its own wait, and
  one that names no sandbox is skipped. A sandbox the answer omits is missing
  (`NotFoundError`; for a delete, done, the handle then `destroyed`), unless the answer could not cover every
  region or carried an item naming no sandbox (or no known one), or an item
  the request did not ask for while one of its ids is not a spelling the
  client can match to the answer (a UUID, plain, hyphenated, braced or as
  `urn:uuid:`, or the base58 sandbox id): then it is
  read again in the next round. A request that fails transiently (see
  below; here every 429 counts as transient)
  is retried in the next round; any other failure ends the waits it read with
  that error, never as a missing sandbox (a 404 of the request itself, from
  an API or a proxy that serves no batched reads, is a 501
  `NOT_IMPLEMENTED`, `NotSupportedError`, not a not-found). The event-stream final check's one read is the
  exception: it is never retried (see above), and once sent it is had even
  if the stream stops deciding, or recovers, before its answer; the batched
  reads follow it only if no stream can decide then.
- **A stream that refuses the credential three times in a row** (three
  closes with code `4401` in a row; the stream's first frame, or a close or
  failed connect of another kind, starts the count again, while a refused
  stream ticket (429) leaves it as it is) is the exception: it ends that
  stream's waits with `AuthenticationError` (401, `UNAUTHORIZED`, source
  `SDK`, so it can be told apart from the API's own refusal), and they are
  not read in batches. A stream ticket refused with 401 or 403 ends them
  the same way, with the API's own error. The first two `4401` closes are
  retried after the reconnect back-off (under 1 s), with no batched reads.
  A refusal does not reset the count, so a wait that starts later tries the
  stream again, and a `4401` on that connect, with no frame and no close or
  failed connect of another kind in between, ends it at once.
- **A sandbox id too long for any request** (more than 10,997 encoded
  bytes), and **an id of another kind** (a volume, image, snapshot or
  function id: `vol_`, `img_`, `snap_` or `fn_` with a well-formed body,
  optionally followed by `-` and a region tag), are refused with
  `BadRequestError`, whether or not a region tag follows, by every wait and
  lifecycle call before any request: such an id never shares a batched read
  with other waits.
- **After an accepted `start()`, `resume()` or `restart()`** whose answer
  carries a `version`, a report (a stream frame, a batched read or a plain
  read) of an older version decides nothing: it is from before the call. A
  sandbox reported back at rest (`stopped`, or `paused`) with no start
  pending ends the wait: `QueueTimeoutError` when no runner took the start
  in time (`lastError` `QUEUE_TIMEOUT`, or the stream's `start_timed_out`
  event), otherwise `SandboxTerminalStateError` with the sandbox's error.
  One at rest with a start pending (`startPending`) keeps the wait going. A
  spent budget then throws `RequestTimeoutError` with the message `sandbox
  <id> is still waiting to start; it will start when capacity frees up, or
  call stop() to cancel`: the start goes on server-side. Against an API that
  answers without a `version`, these waits behave as the rest of this list
  describes. A wait that follows such a version never holds its reads: it
  shares unheld `GET /sandboxes/batch-wait` rounds (events off, no working
  stream, the final check, confirming reads) and is decided by its item's
  own `version`, `start_pending` and `last_error`. An item that carries no
  `start_pending` (an older API) or reports `version` 0, a failed batched
  read and a batched answer that omits the sandbox send the wait to a
  plain, unheld `GET /sandboxes/{id}` instead (from then on for its polled
  reads). A confirming read that leaves out `start_pending` or `last_error`
  takes the stream report's only at the reported status and version.
- **`create*()`** throws `SandboxTerminalStateError` when its response or wait
  reports a terminal state, including when `waitSeconds` is 0 or the server
  spent the wait budget. A create never placed before its
  `createTimeoutSeconds` (`error` `queue_timed_out`) throws its subclass
  `QueueTimeoutError`; one placed but not booted in time keeps
  `SandboxTerminalStateError` with `reason` `boot_timed_out`. A not-found during the wait is the same error with
  state `destroyed`; without a reported wire status, `rawState` is unset.
  `operation` is `create`, `sandboxId` identifies the sandbox for recovery,
  and `reason` preserves the server's state explanation when provided.
  A spent budget, or a failed SDK or API read, with no terminal report pending
  returns the handle instead.
  Cancellation and unexpected errors that are not a `DaytonaError` propagate.
- **`fork()`** still returns the handle when its wait ends with an SDK error
  (a terminal state, a spent budget or a failed read); wait on the handle (for
  example `wait({ until: 'started' })`) to get the error. An unexpected error
  that is not a `DaytonaError` propagates.

The handle takes a reported error message verbatim (a report without one
clears it); its other fields, the timestamps and lifecycle-policy deadlines
included, stay as of the last read (`refreshData()` reloads them).

Every wait that reads the server (sandbox waits, `docker.waitUntilReady()`,
`images.get()` / `snapshots.get()` with `wait: 'ready'` and a positive
`timeoutSeconds`, the readiness waits of `images.pull()` and
`createFromBuild()`) retries a read that fails transiently (no response, a
stalled read, HTTP 429 other than `LIMIT_EXCEEDED`, or a 5xx other than 501)
with backoff (200 ms doubling to 5 s, or the server's retry hint when longer:
the error's `retryAfterMs` / `retryAfterSeconds`, else the `Retry-After`
header) within the same budget, and never sooner than the wait's own poll
spacing (for batched sandbox reads 1 s, growing to 2 s as described next;
for the reads after a macOS sandbox was seen reaching `started`,
200 ms doubling to 2 s; 500 ms for Docker; 1 s for image and snapshot
readiness). Sandbox waits that no
events stream can decide (the stream off or unavailable) are read together,
up to 200 sandboxes and 11,000 bytes of URL-encoded ids per request (each id
counted with its 3-byte `%2C` separator, under the API's 12,288-byte query
limit); successive reads start at least 1 s apart, 2 s while none of their
sandboxes changes, and a read the server held past the next one's start is
followed after that read's lengthening (at most 0.4 s), counted from its
answer. A 429 or 503 with a retry hint holds every such read of the
client back until the hint has passed; one without a hint holds its batch
until the next round. The fallback batch rounds retry a transient failure
within the budget; the confirming reads and the final check's read do not
(see "How waits work"). When the budget runs out,
its timeout error carries the last failed read as `cause`. A wait without a
deadline keeps
retrying until the server answers or the client is closed (which ends it with
`ClientClosedError`); `images.get()` / `snapshots.get()` with
`wait: 'ready'` but no `timeoutSeconds` make a single server-default hold and
do not retry. Any other failure, such as an authentication error, is thrown
at once. The one read of an event-stream wait's final check (see
[How waits work](#how-waits-work)) is not retried: a transient failure of it
leaves the wait to time out, with that failure as its cause.

`start()` cold boots a stopped sandbox (Linux, Windows or macOS), or a paused
Linux or macOS sandbox, from disk. On a paused sandbox,
it discards saved memory and running processes; `resume()` is the paused-only,
memory- and process-preserving operation. This applies to both
handle methods and `daytona.v2.start(sandboxOrId)` / `daytona.v2.resume(sandboxOrId)`.
For every sandbox class, `start()` immediately submits a start request without first reading metadata,
even when the cached state is running or transitioning. It does not skip running
sandboxes, join another start, or wait out a stop or pause before submitting.
The API decides whether start is allowed (currently a conflict for running or
transitioning sandboxes); typed errors propagate unchanged, without a fallback.
`create*()` (for `createFromBuild()`, only its sandbox submission, never the
image build), `start()` and `resume()` retry explicit capacity refusals: HTTP 503
with any code (for a start or resume, the platform's "no runner free right
now"), or 429 except `LIMIT_EXCEEDED`. A body retry hint, then a
`Retry-After` header, takes precedence over fallback pauses of 1, 2, 4, 8,
then at most 10 seconds. Other errors, including connection failures and HTTP
500, are not retried. Creates retain the same idempotency key and body; a
start or resume sends its `queueTimeoutSeconds` body on every attempt.
The wait budget (default 60 seconds) bounds capacity retries. Only refused
attempts and retry pauses reduce the readiness budget, not the accepted
request's duration. Creates also subtract the server's reported hold.
A create's zero wait disables retries and readiness; for start/resume, zero
leaves both retries and readiness unlimited. Above the timer maximum is unlimited.
The budget only admits attempts: an admitted POST keeps the same request timeout it would have without retries and its actual
outcome, even if it finishes after the budget expires.
A refusal that is not retried, or one past the budget, is thrown with its
retry hint on `retryAfterSeconds` (the body's, else the `Retry-After`
header's). `restart()` does not retry: a retry would restart the sandbox
again. With no refusal, `start()` and `resume()` keep the full readiness
budget after acceptance; otherwise they deduct only refused attempts and
pauses, and the accepted answer arms the wait's version fence. The wait is the one
[How waits work](#how-waits-work) describes; a resume that follows a
version reads without holding for `running`, since the return to `paused`
that ends a resume no runner took would not release such a hold. Against an API that answers
without a `version`, a `started` the events stream already held before the
request may predate it, so it ends the wait only once the snapshot of a fresh
subscribe (or a live event) shows it, and `stopped` and `paused` are no
failures of a start: a sandbox that stays in one runs the budget out.

#### Queued starts (start, resume, restart)

An accepted `start()`, `resume()` or `restart()` may wait on the platform for
capacity. `queueTimeoutSeconds` bounds that wait (`-1` for the deployment's
maximum; omitted, the server's default of one day applies, capped by the
deployment) and is sent only when you pass it. A short value (for example 10
to 30) fails fast for a caller that tries another region next:

```ts
import { QueueTimeoutError } from '@daytona/sdk/v2'

try {
  await sandbox.start({ queueTimeoutSeconds: 30, timeoutSeconds: 60 })
} catch (e) {
  if (e instanceof QueueTimeoutError) {
    // No capacity in time: the sandbox is stopped again, its data intact.
    console.log(e.operation, e.state, e.timeoutAt)
  } else throw e
}
```

When no runner takes the start in time, the call throws `QueueTimeoutError`
and the sandbox is back at rest (`stopped`, or `paused` after a resume) with
its data intact; `sandbox.lastError` reads `QUEUE_TIMEOUT` and a new call
starts it again. While a start is pending, `sandbox.startPending` is `true`
and `sandbox.startTimeoutAt` is its deadline. `timeoutSeconds` is only the
client's wait: when it runs out first the call throws `RequestTimeoutError`
(`sandbox <id> is still waiting to start; it will start when capacity frees
up, or call stop() to cancel`) and the start goes on. `stop()` cancels a
pending start, resume or restart: the sandbox returns to its resting state
with its data kept, and when the API answers the stop with `paused` (a resume
no runner had taken) `stop()` waits for `paused` instead of `stopped`. Once
the API accepts the stop, `startPending` is `false` and `startTimeoutAt` is
unset, however its wait ends. Closing the client, abandoning a call or timing out its
wait never cancels anything server-side. There is no queue position or
estimate.

`start()`, `stop()`, `pause()`, `resume()`, `restart()` and `delete()` accept
`{ timeoutSeconds }` with the same default and unbounded form. They wait for
completion: `stop()` returns at `stopped` (at `paused` when it cancels a
pending resume no runner had taken), and `delete()` returns at
`destroyed` (a sandbox disappearing during deletion also means completion).
Client methods accept a sandbox or its ID and the same options, for example
`daytona.v2.stop(sandbox.id, { timeoutSeconds: 120 })`. They wait as described in
[How waits work](#how-waits-work). A `pause()` that fails (the sandbox
returns to `started`) throws `SandboxTerminalStateError` once that state is
confirmed, as [How waits work](#how-waits-work) describes (without the
stream, up to one 30-second held read later). The server decides which
lifecycle actions the sandbox supports: `stop()`, `pause()`, `resume()` and
`fork()` need a persistent sandbox (`sandbox.persistent`), and on one that is
not the API throws `ConflictError` (409). Create one with `persistent: true`
(`create()`, `createFromBuild()`, `createMacos()` or `createWindows()`).

`fork({ waitSeconds: 60 })` has its own wait budget; fractions are allowed,
`0` skips waiting, and a value above about 24.8 days waits with no deadline. Once their create or fork request succeeds, these calls
return the handle however the readiness wait ends, including a failed wait
read. These calls take no cancellation signal. A raised create or fork means the request itself failed, except for
`SandboxCreateRequestTimeoutError` and `SandboxCreateConnectionError` (they
carry the idempotency key because a sandbox may exist) and an unexpected
non-SDK error during the wait. A running persistent Linux source produces a running fork; otherwise
the fork is paused if the source was paused and memory was retained, or
stopped. macOS forks copy only disk: a running source waits for `started`;
a paused or stopped source waits for `stopped`, within the same wait budget.

`fork()`, `captureImage()` and `createSnapshot()` automatically retry
`SANDBOX_TRANSITION_IN_PROGRESS` conflicts for up to 30 seconds from their
first submission attempt. Delays use `retryAfterSeconds`, clamped to 1–5
seconds. Other conflicts are not retried, and expiry throws the last conflict.
The window limits new retries; an admitted request keeps its normal request timeout.
This applies to a fork's source still starting, stopping or pausing; image capture
still starting (Linux, Windows) or stopping (macOS); and memory snapshot creation
still starting.
`images.delete()` and `snapshots.delete()` retry the same code, for up to 30
seconds, when the API sends it because the only sandboxes still referencing
the artifact are being deleted (common right after deleting a sandbox). An API
that does not send that code for deletes yet answers a plain `CONFLICT` there,
as it does while a live sandbox still uses the artifact; a plain `CONFLICT` is
thrown at once, so retry it after a moment right after deleting a sandbox.
Fork's readiness wait budget starts after acceptance, independently of retries.

`await sandbox.delete()` and `await daytona.v2.delete(sandbox)` also cancel a
create that is still queued or booting, and delete the sandbox and its data
even while a start or resume is pending (use `stop()` to cancel only the
pending start). They wait until the
sandbox is `destroyed` (a 404 for the sandbox while waiting counts as
destroyed; a failed batched-read request does not). A sandbox with volumes
attached stays `destroying` until the platform has finished with
its volumes: usually seconds, but minutes when a lot of volume data is written
at the end, so give `delete({ timeoutSeconds: 600 })` a budget that covers it.
If that takes too long, the sandbox reports `error` and the wait throws
`SandboxTerminalStateError`; when the server explains why the deletion did not
finish, that is its `reason`. Such a sandbox can still reach `destroyed`
later. To keep waiting for it, catch the error, pause for a few seconds and
call `sandbox.wait({ until: 'destroyed', timeoutSeconds: 600 })`: while the
sandbox still reports `error`, the call throws again at once.

Reaching `destroyed` does not guarantee that deleting an image or snapshot
will succeed: deleting the image or snapshot immediately afterwards can still
throw `ConflictError` (409) while references are being released. A missing
sandbox during `wait()` throws `NotFoundError`; only `delete()` maps a 404 to
`destroyed`.

## Errors

The root `DaytonaError` (from `@daytona/sdk`) catches errors from both
namespaces and types `statusCode`, `code`, and `source`. The v2 classes
(`import { NotFoundError, … } from '@daytona/sdk/v2'`) have the same names as
in the Python SDK: `BadRequestError`, `AuthenticationError` (401),
`ForbiddenError` (403), `NotFoundError`, `ConflictError`, `RateLimitError`,
`RequestTimeoutError` (408), `ClientTimeoutError` (the client's own request
timeout), `ConnectionError`, … They also expose `traceId` (v0 errors carry
none), and the status-level bases have code-specific subclasses so you can
catch as broadly or narrowly as you need. The error name of a root or
`@daytona/sdk/v2` class is its class name (`'NotFoundError'`), also in
minified production bundles; your own subclasses keep theirs (errors from
`daytona.v0` are the 0.x SDK's, named as in 0.x). A call into a sandbox that is not
running (a stopped one), through `sandbox.process`, `sandbox.fs`, `sandbox.git`
or the other in-sandbox namespaces, throws `SandboxNotRunningError` (409,
`SANDBOX_NOT_RUNNING`), a `ConflictError`, not `NotFoundError`; its preview URLs
answer 409 too. Start the sandbox and retry. `code` and `source` are open
vocabularies: a code this release does not know is kept as sent and the error
is the class for its HTTP status; the `codes` namespace lists the known codes
per source (`codes.API_ERROR_CODES`, `codes.CODE_STATUS`,
`codes.isKnownErrorCode`, …). The SDK never follows an HTTP redirect: a 3xx
response throws `DaytonaError` with its `statusCode` (source `SDK`). A
command, code run, process wait or log read, or git remote call cancelled
through its `signal` throws `DaytonaError` with `statusCode` 499 and
`code` `'REQUEST_CANCELLED'` (source `SDK`, the signal's reason as `cause`);
for a file transfer it is `TransferCancelledError`, which carries the same
code, so `error.code === 'REQUEST_CANCELLED'` matches both. Two calls that
also take a `signal` end differently: `streamLogs()` with the runtime's
`AbortError`, and `followBuildLogs()` with `BuildLogInterruptedError` (code
`BUILD_LOG_CANCELED`). The standard errors' constructors take the
message plus an `ErrorOptions` object (`statusCode`, `code`, `source`,
`traceId`, `cause`, …), so tests can build the errors your code handles. A few
specialised errors build their own message from what identifies them instead:
`SandboxTerminalStateError(sandboxId, state, options?)` (`options`:
`{ rawState?, reason?, operation? }`),
`QueueTimeoutError(sandboxId, state, options?)` (the same options plus
`timeoutAt`),
`SandboxCreateRequestTimeoutError(idempotencyKey)`,
`SandboxCreateConnectionError(idempotencyKey, detail)`,
`DockerWaitTimeoutError(status?)` and `DockerNotReadyError(status)`.

Ordinary API requests are not retried: a 429 or 5xx response throws its
error at once, and the only automatic retry of one is the single retry after a
401 that refreshes the credential. Retry yourself where the operation is safe
to repeat. A few specialised paths do retry on their own, within their own
budget: sandbox creates/start/resume (explicit capacity refusals, as described
above; `restart()` does not retry), build-context uploads (each part and the completion request, up to 3
attempts each), process waits (a long poll cut by a connection
failure or a client timeout), and the build-log followers and sandbox events
stream (they reconnect). An error's `retryAfterSeconds` comes from the
`retry_after_seconds` field of the error body; when the body gives no hint,
a `Retry-After` response header sets it (and `retryAfterMs`, its value in
milliseconds), so a header-only 503 still says when to try again. A client-side timeout ends the SDK's wait, not the
work it started in the sandbox or on the platform.

```ts
import { DaytonaError } from '@daytona/sdk'

try {
  await daytona.v2.get('missing')
} catch (e) {
  if (e instanceof DaytonaError) console.log(e.statusCode, e.code)
}
```

A request refused because your organization has hit one of its limits (for
example the maximum number of concurrent sandboxes) throws
`LimitExceededError` — a `RateLimitError` that also carries the limit's name
as `limit`, and the counts as `current` and `max` when the refusal reports
them. For the limits Daytona determines for each organization (total and
persistent sandboxes, volumes, images and snapshots) the refusal still names
the limit but leaves out the counts, so `current` and `max` are `undefined`;
contact support to request a higher one. Other rate-limited requests keep throwing plain `RateLimitError`.
A create's `LimitExceededError` is never retried. Today it names the running
quota; once queueing of above-quota work is enabled, a create beyond the
running quota waits in the queue instead, and the refusal comes only when the
queued backlog is full too (`limit` is `max_queued_vms`), so do not build on
it firing at the running quota.

`QueueTimeoutError` is a `SandboxTerminalStateError` (409, `CONFLICT`, source
`SDK`, so a `catch` of that class keeps catching it) that is also a
`DaytonaTimeoutError` of the root package. It means the sandbox waited for
capacity until its queue deadline and was not placed; `timeoutAt` is that
deadline (RFC 3339) when known, and `operation` names the call:

- `create` (any `create*()`): the create was never placed before its
  `createTimeoutSeconds` (server default: the organization's default queue
  timeout when one is set, otherwise one day). The sandbox stays readable
  as `error` (`rawState` `failed`, `reason` `queue_timed_out`) until you
  delete it. A retry with the same idempotency key within one hour returns
  the same failed sandbox and throws again: retry with a new key (in another
  region, say), or delete it first. A create placed but not booted in time
  throws `SandboxTerminalStateError` with `reason` `boot_timed_out` instead.
- `start`, `resume` or `restart`: see [Queued starts](#queued-starts-start-resume-restart).

An image build no builder took before its `createTimeoutSeconds`
(`images.build()`, `images.buildFromContext()`, `images.pull()` and
`createFromBuild()` accept it; omitted, the server's default of one day
applies, `-1` asks for the deployment's maximum, and the image methods refuse
`0` with `BadRequestError` before any upload or request) fails with `error`
`queue_timed_out`:
`images.pull()` and `createFromBuild()` throw `ImageBuildTimeoutError` with
`reason: 'queue_timed_out'` (no sandbox is created). An image waiting for a
builder reads `queued` or `pending`; `buildStartedAt` and `queueWaitSeconds`
report when its build started and how long it waited, once it has.

Every `iter()` (and `ports.iterEndpoints()`) reads a page again after a
transient failure: a dropped connection, or an HTTP 429 (other than
`LIMIT_EXCEEDED`), 502, 503 or 504. A page gets at most three reads, and a
retry waits at least as long as the server's retry hint (the error body's or
the `Retry-After` header); a hint above 10 seconds ends the walk at once,
without a retry. The error the walk itself throws carries `pageCursor`, the
cursor of the page that failed (`undefined` for the first page): pass it as
`cursor` to the same `iter()` call to resume with that page, after the items
already yielded. Keep your own handling of each item outside the `try`, so
its errors are not mistaken for the walk's:

```ts
import { DaytonaError } from '@daytona/sdk/v2'

async function* allSandboxes() {
  let cursor: string | undefined
  for (let attempt = 0; ; attempt++) {
    try {
      for await (const sandbox of daytona.v2.iter({ cursor })) yield sandbox
      return
    } catch (e) {
      if (!(e instanceof DaytonaError) || attempt === 2) throw e
      cursor = e.pageCursor // resume at the page that failed
    }
  }
}

for await (const sandbox of allSandboxes()) await handle(sandbox) // errors thrown here are not caught above
```

On a sandbox that is deleted or being deleted, `setLabels()`,
`updateLifecyclePolicy()`, `resetIdleTimer()` and the preview-endpoint calls
(`ports.expose()`, `ports.listEndpoints()`, `ports.previewLink()`,
`ports.signedPreviewLink()`) throw `ConflictError` (`CONFLICT`);
`ports.unexpose()` and `ports.expireSignedPreviewLinks()` still work.

## Versioning and releases

See `docs/VERSIONING.md` and `CHANGELOG.md` in the
[repository](https://github.com/daytona/clients).
