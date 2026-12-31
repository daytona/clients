# Daytona Python SDK

The official Python SDK for Daytona sandboxes. Import module and package name
are both `daytona`.

## Install

```bash
pip install daytona                # the latest stable 2.x release
pip install 'daytona[otel]'        # adds OpenTelemetry request spans
pip install 'daytona[v0-sdk]'      # adds the v0 namespace (Daytona().v0)
```

Pre-releases (alphas and release candidates) are published too, when there
is one to try. Install one by pinning its exact version
(`pip install daytona==X.Y.ZaN`, or `X.Y.ZrcN`). `pip install --pre daytona`
does not select a pre-release: it lets pip consider pre-releases alongside
stable releases and installs the highest version of all, which is a stable
release whenever no newer pre-release exists.

The legacy package name `daytona-sdk` (`daytona_sdk`) is published only from
the 0.x line: installing or upgrading it never gives you 2.x. Install
`daytona`.

Python 3.10+.

## Quickstart

`Daytona` is the synchronous client. `AsyncDaytona` is the asynchronous one.
Every operation goes through a version namespace: `d.v2` for the current API,
or `d.v0` for the previous Daytona API (requires `daytona[v0-sdk]`; see
[v0 API](#v0-api) below).

Resource types (`Sandbox`, `Image`, `ImageBuilder`, …) live in `daytona.v2` or
`daytona.v0`. Importing them from the package root raises an `ImportError` that
names where to import from. The clients are the other way round: the root is the
only way to build one (`Daytona().v2`, `Daytona().v0`), and neither namespace
exports `Daytona`, `AsyncDaytona` or `DaytonaConfig` (`from daytona.v2 import
Daytona` raises an `ImportError` naming the root form). To annotate a stored
client, import its type from the root: `DaytonaV2Client` / `AsyncDaytonaV2Client`
(and `DaytonaV0Client` / `AsyncDaytonaV0Client`, which need the `v0-sdk`
extra).

```python
from daytona import Daytona, DaytonaConfig

with Daytona(DaytonaConfig(api_key="dtn_...")) as d:
    d.v2.images.pull("python:3.12", name="py312")  # waits until ready
    sandbox = d.v2.create("py312", wait_seconds=60)
    # create() returns the handle even if its wait ended before the sandbox started
    if sandbox.state != "started":
        sandbox.wait()
    result = sandbox.exec("python -V")
    print(result.exit_code, result.output)
    d.v2.delete(sandbox)
```

`images.pull()` waits until ready by default. Set `wait=False` to skip the
readiness wait, or `timeout=120` for a 120-second budget (`None`, `0` or a
value above about 24.8 days is unbounded). A failed import raises `ImageBuildFailedError` with the server's
error message, except one that no builder started in time (`error ==
"queue_timed_out"`), which raises `ImageBuildTimeoutError` with `reason ==
"queue_timed_out"`. `images.build()` remains non-waiting. Both take the same image
options (`name`, `builder_sandbox`, `cpu_arch`, `idle_expiry_seconds`) and
`create_timeout_seconds` (the server-side budget for the wait for a builder;
see [Waiting for capacity](#waiting-for-capacity)), and their
submission is an ordinary request, bounded by `request_timeout`.

Image names may not start with a resource id prefix (`img_`, `snap_`, `sbx_`,
`vol_`, `fn_`): such a name raises `ImageNameReservedError`. A named
`images.pull()` whose name already exists for different content or import
options (source, builder region, CPU architecture) raises `ImageNameTakenError` (409
`IMAGE_NAME_TAKEN`) and changes nothing; an identical one returns the existing
image (a failed one is imported again). Capturing or promoting to a name that
exists raises `ImageNameTakenError` too.

A request that would start a new Dockerfile build (`images.build()`,
`images.build_from_context()`, `create_from_build()`) raises `OrgSuspendedError`
for a suspended organization and `ProjectBudgetExceededError` for a project at
its monthly budget. A registry import (`images.pull()`, or a bare
`ImageBuilder.from_registry(...)` with no further steps) starts no build and is
not refused.

`with Daytona(...) as d:` releases the client's connection pools when the block
ends (also on cancellation). A short script may instead let the interpreter
finish — teardown drops the sockets. In a long-lived process, prefer one
`Daytona` for the process's lifetime, or close each one you create: a client
you drop without closing keeps its idle keep-alive connections open until
interpreter exit.

Closing a client releases its connections; it does not delete or stop the
sandboxes it created. Clean up sandboxes while the program still runs, for
example in a `try`/`finally` around the code that uses them:

```python
with Daytona() as d:
    sandbox = d.v2.create()
    try:
        sandbox.process.run("echo hello")
    finally:
        sandbox.delete()
```

Cleanup registered with `atexit` (or run by a finalizer at interpreter
shutdown) never works: the SDK refuses a request made from an `atexit` handler with
`ClientClosedError` before sending it, with the sync or the async client. A
request or file transfer from another thread still running after the program
ended (or while Python stops its thread pools at exit) raises the same error
when it needs a thread pool Python has already stopped, such as for a DNS
lookup or for writing a downloaded file.

`d.v2` on the sync `Daytona` runs the async implementation on a private
background event loop and blocks the calling thread. Calling it from inside a
running event loop raises immediately instead of silently stalling that loop —
use `AsyncDaytona` there (in a Jupyter notebook, whose cells run inside an
event loop, use `AsyncDaytona` and `await` its calls). `AsyncDaytona` runs on
asyncio event loops, uvloop included; other async frameworks such as Trio are
not supported. `d.v0` keeps the 0.x SDK's own behaviour: its sync
calls run (and block) wherever they are made, as they always did; from async
code use `AsyncDaytona().v0`.
A client created before `fork()` must not be used in the child; construct a new
one.

The root owns its namespace clients: close the root (`with Daytona(...)` or
`root.close()`), not `root.v0` / `root.v2` directly; a namespace client closed
on its own stays cached and fails on later calls. Closing is optional.
After closing, new requests on a stored v2 client or any of its handles raise
`ClientClosedError` (`CLIENT_CLOSED`, source `SDK`, no HTTP status).
Accessing `root.v2` after `root.close()` builds a fresh working client.
Configuration dataclasses, including `DaytonaConfig` and `SandboxEventsConfig`,
accept keyword arguments only. Error `status_code` must be an integer (not a
boolean) or `None`; invalid types raise `TypeError`.
A non-Cloud `DAYTONA_API_URL` emits a warning once per process: SDK 2.x ignores
this legacy variable. Use SDK 0.x for a custom API URL.
`with Daytona(...)` or `close()` releases the v2 client's
HTTP pools and stops its loop thread right away, and closes the v0 client's
event socket (and its OpenTelemetry provider, with `otel_enabled`); a client you never close is shut down the
same way at interpreter exit, so a short script can simply fall off the end.
Close explicitly in long-running processes that create many clients, or when you
need the connections gone now. Waits share one WebSocket per
regional API endpoint among clients with matching connection settings and events configuration
on the same event loop; closing the last of them closes it.

### AsyncDaytona

`AsyncDaytona` is the same SDK with coroutines instead of blocking calls. It
returns `AsyncSandbox`, `AsyncProcessHandle`, and so on — the async twin of
every type `Daytona` returns.

Fan out the way an orchestrator does — every handle is cheap and shares the
client's connection pool:

```python
import asyncio

from daytona import AsyncDaytona, DaytonaConfig


async def main() -> None:
    async with AsyncDaytona(DaytonaConfig(api_key="dtn_...")) as d:
        sandboxes = await asyncio.gather(*(d.v2.create_from_snapshot("worker-snapshot") for _ in range(100)))
        # Each handle comes back even if its wait ended before the sandbox started:
        # wait for the rest, and keep going when some end in a terminal state.
        await asyncio.gather(
            *(sb.wait() for sb in sandboxes if sb.state != "started"), return_exceptions=True
        )
        for sb in sandboxes:
            if sb.state != "started":
                print(f"{sb.id} did not start: {sb.state} {sb.error or ''}")
        ready = [sb for sb in sandboxes if sb.state == "started"]
        results = await asyncio.gather(*(sb.exec("python train_step.py") for sb in ready))


asyncio.run(main())
```

`async with` releases the client's connection pools when the block ends.

`DaytonaConfig` reads `DAYTONA_API_KEY` and `DAYTONA_JWT_TOKEN` from the
environment when the fields are omitted. Both credentials serve `d.v0` and
`d.v2`. The 2.x client trims environment values of whitespace and a leading
or trailing byte order mark (`d.v0` reads them as the 0.x SDK does), and a
blank one counts as unset;
values you pass in `DaytonaConfig` are used as given, and an empty one
(`api_key=""`, …) raises `BadRequestError` instead of falling back to the
environment. The API key or JWT is the exception to "as given": surrounding
spaces, tabs and line breaks are trimmed from it too, so a key read from a
file with a trailing newline is sent without it. A key or JWT you pass that
is blank after trimming, or one from either source that contains a character
other than printable ASCII, makes `d.v2` raise `BadRequestError` before any
request; the message never contains the value. `d.v0` keeps the 0.x SDK's own handling of the
credential. `Daytona(config)` copies the config when it is built: changing
the object afterwards has no effect on the client. Additional env vars:

- `DAYTONA_ORGANIZATION_ID` — scopes a JWT for the v0 namespace.
- `DAYTONA_PROJECT_ID` — scopes a JWT for the v2 namespace.
- `DAYTONA_V2_API_URL` — selects another v2 API endpoint (a regional endpoint,
  as `daytona region list` in the CLI shows them, or a test environment). When unset, the SDK connects to the Daytona API. `d.v0` always
  uses its own production URL. SDK 2.x never routes using `DAYTONA_API_URL`, the 0.x
  SDK's variable.
- Credentials: `d.v2` reads `DAYTONA_*` variables from the process
  environment only. `d.v0` keeps the 0.x SDK's behaviour of also reading
  `.env.local` / `.env`, so a key kept only in a `.env` file reaches `d.v0` but
  not `d.v2`; export it, or pass `api_key=` in `DaytonaConfig`.
- `DAYTONA_OTEL_ENABLED` — enable client spans when `daytona[otel]` is
  installed.

Set `request_timeout=` **(seconds; default 60; `0`, or a value above 2,147,483.647 (about
24.8 days), means no limit)** to change
the total time one ordinary request may take before it raises
`ClientTimeoutError`. Waits and long polls use their own budget, streams are
bounded only until their response arrives, and file transfers have no total
limit but fail with `ClientTimeoutError` once no bytes move for that long
(with `request_timeout=0` they are not bounded at all).
Set `max_response_bytes=` **(an integer; `None` keeps the 1 GiB default, `0`
means no limit, and any other value is a `BadRequestError`)** to cap every
response body the SDK holds in memory whole: a larger body raises
`PayloadTooLargeError` before it is read in full (an error response keeps its
status's error).
Set `connection_pool_maxsize=` to cap the HTTP connections of each pool the
`v2` client keeps (one for API calls, one for calls into sandboxes; default 100,
all of them reusable while idle; `d.v0` keeps its own default unless you set it).
Every call, streams and watches included, holds one connection of its pool
until it returns or closes, long `exec` runs and waits too; build-log follows
use connections of their own. A call beyond the cap waits for a free
connection and raises `ClientTimeoutError` if none frees up in time, so raise
the cap when you keep more calls than that open
at once. Set `otel_enabled=True` to emit client spans when `daytona[otel]` is installed.
The extra brings only `opentelemetry-api`; spans are exported only once your
application configures an OpenTelemetry SDK tracer provider (and exporter) —
the SDK never installs one itself.

Use **exactly one** authentication mode:

- `api_key="dtn_..."` for a project API key.
- `jwt_token="...", project_id="..."` to exchange a signed-in user's JWT for a
  short-lived project-scoped platform token automatically.

The `target` field on `DaytonaConfig` is deprecated and applies only to
`d.v0`: pass `target=` to each v0 sandbox create
(`CreateSandboxFromSnapshotParams(target="eu")`) or `region_id=` to each v0
snapshot create instead. For v2, pass `region=` to each create.

### v0 API

`d.v0` gives access to the previous Daytona API through the 0.x Daytona SDK,
vendored into this package at a pinned release. It requires the `v0-sdk` extra —
accessing it without the extra raises `ImportError` naming the install command.
A program that only uses `d.v2` never imports v0 code.

```bash
pip install 'daytona[v0-sdk]'
```

```python
from daytona import Daytona, DaytonaConfig
from daytona.v0 import Sandbox  # resource types live in the namespace

with Daytona(DaytonaConfig(api_key="dtn_...")) as d:
    sandboxes = d.v0.list()
```

The root client is the only way to build a v0 client: `daytona.v0` exports the
resource types and v0's own errors, but not `Daytona`, `AsyncDaytona` or
`DaytonaConfig`. `from daytona.v0 import Daytona` raises an `ImportError` that
names the root form.

Names that exist in both namespaces are also exported with a version suffix, so
a single file can use both without renaming:

```python
from daytona.v0 import Sandbox as SandboxV0  # or import SandboxV0 directly
from daytona.v2 import Sandbox as SandboxV2  # or import SandboxV2 directly
```

**Migrating from v0:**

| v0 code | SDK 2.x |
|---|---|
| `pip install daytona` | `pip install "daytona[v0-sdk]"` |
| `daytona.create(...)` | `daytona.v0.create(...)` |
| `from daytona import Sandbox` | `from daytona.v0 import Sandbox` |
| `from daytona import Daytona` then `Daytona()` | `from daytona import Daytona` then `Daytona().v0` (not `daytona.v0.Daytona`, which SDK 2.x does not export) |
| `DaytonaConfig(api_url=...)` / `DAYTONA_API_URL` for a custom API URL | stay on SDK 0.x: SDK 2.x targets Daytona Cloud and never routes using `DAYTONA_API_URL` |

### Creating without an image

`d.v2.create()` with no image boots the platform default image, where the
deployment configures one. `d.v2.images.list(platform="true")` lists the
platform images; the default one, if any, has `default=True`. A platform image
can also be passed by name, for example `d.v2.create("daytona-base")`. When no
default is configured, the create raises `DEFAULT_IMAGE_NOT_CONFIGURED` (400):
register an image and create from it instead,
`d.v2.images.pull("python:3.12", name="py312")` then `d.v2.create("py312")`.

### Regions and safe create retries

`d.v2.create()` accepts an optional `region=` argument that creates the sandbox
in a region listed by `daytona region list` (with `-o json`, each entry
includes `id`, `name`, `available`, and optionally `api_base_url`).
Omitting `region` falls back to the project's default, then the
organization's, then `earth`, which means anywhere and may land in any
geography. Every `d.v2.create*()` method accepts `region=`, including
`create_from_snapshot` and `create_from_build`.

```python
d.v2.images.pull("python:3.12", name="py312")
sandbox = d.v2.create("py312", region="<region>", wait_seconds=60)
```

To run an image build or import in a chosen region, name it on the builder.
`images.build()`, `images.build_from_context()` and `images.pull()` take it as
`builder_sandbox`; `create_from_build()` uses its own `region=` for both the
builder and the sandbox:

```python
d.v2.images.pull("python:3.12", name="py312", builder_sandbox={"region": "<region>"})
```

`region=` on those three `images` methods is deprecated: it works as before
and warns with `FutureWarning`; two different regions raise `BadRequestError`.
The `region` and `available_in` of an `Image` or a `Snapshot` are deprecated
too, because the Daytona API will stop returning them; they read as `""` and
`()` when it does not. To choose where a sandbox runs, set the region when you
create it. If you chose a region when you made the image or snapshot, keep
that value and use it.

A known region that cannot currently accept sandbox creates raises
`REGION_UNAVAILABLE` (409). Some regions are groups of others (a geo area, or
`earth`): a sandbox create may name one and lands in a region inside it, but
image creates need a region that is not a group, and the API rejects a group
with 400. The SDKs do not list regions or CPU types: use the CLI
(`daytona region list`, `daytona cpu-type list --region <region>`).

Every `create*()` sends an idempotency key: the one you pass as
`idempotency_key` (printable ASCII with no leading or trailing space, at most
256 bytes), else one derived from `name` (next section), else a random UUID
per invocation. If the create request times out or loses its connection,
`SandboxCreateRequestTimeoutError` / `SandboxCreateConnectionError` exposes
`idempotency_key`. Retry with that key and **the identical source and create
arguments**; do not start a fresh-key create to recover a lost response. A
changed request under the same key is a 409, never a silent replay of the
original parameters. Keys are scoped to the project and the API
endpoint that served the create, not checked across regions;
changing regions requires a new operation and key. Deleting a sandbox releases
its key at delete intent, so the same key (or the same name) creates a fresh
sandbox afterwards. A create that timed out waiting for capacity keeps its key
for an hour: retrying it with the same key within that hour returns the same
timed-out sandbox and raises `QueueTimeoutError` again. To try again at once,
use a new key (for example in another region) or delete the sandbox first.

### Waiting for capacity

Creates, starts, resumes and restarts are accepted even when no runner has
room right now, and wait for one, on servers that queue them. A server that
refuses instead answers 503: `create*()`, `start()` and `resume()` retry it as
described below, while `restart()` raises it. A limit can still refuse a
request (see the end of this section). A create's answer with status `queued` is
normal. Each kind of request has a server-side budget for that wait:
`create_timeout_seconds` on every `create*()` (by default the organization's
default queue timeout when one is set, otherwise one day, 86400 s) and on
`images.build()` (the build's wait for a builder, one day by default), and
`queue_timeout_seconds` on `start()`, `resume()` and `restart()` (one day by
default), sent only when you pass them (`-1` asks for the maximum). When the
budget runs out:

- a create that was never placed raises `QueueTimeoutError` (a
  `SandboxTerminalStateError`; the sandbox reads `error` with reason
  `queue_timed_out`, and stays readable for a day or until deleted); one that
  was placed but did not boot in time raises `SandboxTerminalStateError` with
  reason `boot_timed_out`;
- a start, resume or restart raises `QueueTimeoutError`, and the sandbox is
  back at rest (`stopped`, or `paused` after a resume) with its data intact
  and `sandbox.last_error == "QUEUE_TIMEOUT"`. Call it again to retry.

While a start waits, `sandbox.start_pending` is `True` and
`sandbox.start_timeout_at` is its deadline, in whatever state the sandbox waits
in. When the call's own `timeout` runs out first it raises
`RequestTimeoutError` saying the sandbox is still waiting to start: the start
goes on. Nothing you do on the client side (a timeout, a cancelled task, a
closed client) cancels work on the server. To cancel, call `delete()` for a
create (it deletes the sandbox) and `stop()` for a start, resume or restart (it
keeps the sandbox and its data; `delete()` would delete them).

To fail fast, for example to try another region instead of waiting, pass a
short budget (`create_timeout_seconds=30` on a sandbox create,
`queue_timeout_seconds=30` on a start) and catch `QueueTimeoutError`. An image
build that no builder started in time is different: the image ends `failed`
with `error == "queue_timed_out"`, and `create_from_build()` raises
`ImageBuildTimeoutError` with `reason == "queue_timed_out"`.
`LimitExceededError` (429 `LIMIT_EXCEEDED`) is never
retried; its `limit` names the limit reached, today the organization's running
quota. Once queueing of work above the running quota is enabled for your
organization, it is returned only when the queued backlog
(`limit == "max_queued_vms"`) is full as well, so do not build on it firing at
the running quota. The platform exposes no queue position or estimated wait,
and `d.v2.get_limits()` reports queued work (`sandboxes.queued`) apart from
`sandboxes.concurrent`; the two are never summed. Lists can hold up to the
running quota plus ten times that in queued work plus a day of timed-out
creates: follow `next_cursor` rather than expecting one page.

```python
from daytona.v2 import QueueTimeoutError

try:
    sandbox.start(timeout=120, queue_timeout_seconds=60)
except QueueTimeoutError:
    ...  # no capacity within a minute: the sandbox is stopped again, data intact
```

Sandbox `create*()`, `start()` and `resume()` retry only explicit HTTP 503
refusals (any code) and HTTP 429 except `LIMIT_EXCEEDED`. They use the server's
retry hint, otherwise 1-second backoff doubling to 10 seconds. The retry
budget is the call's `wait_seconds` or `timeout`; a retry that cannot fit
raises the last refusal unchanged. Only refused attempts and retry pauses are
deducted from readiness, not the accepted request's duration. Without a refusal,
the existing readiness budget is unchanged.
Create's zero wait disables retries and readiness; lifecycle's zero timeout
leaves both unbounded, as do values above about 24.8 days. A refusal that is
raised carries the server's retry hint: `retry_after_ms` when the body gives
milliseconds, `retry_after_seconds` when it gives seconds, else
`retry_after_seconds` from the `Retry-After` header, rounded up.
An admitted POST keeps the same request timeout it would have without retries,
and its actual outcome.
Connection failures and client timeouts are never retried automatically.
Creates keep the same key and body on every attempt, retain their server hold,
and also subtract the server's reported hold from readiness. Build submission
and upload in `create_from_build()` are not capacity-retried.

### Names, get-or-create and `find_by_name()`

Sandbox names are **not unique** — they are display metadata — but a named
create is also the handle of the one-sandbox-per-end-user pattern. Every
`create*(name=…)`:

- stamps the name as a label, `labels["name"] == name`, next to any labels you
  pass (an explicit `labels["name"]` that disagrees with `name=` is rejected
  before any request, and so is a blank name: omit `name` for a generated one);
- derives a stable idempotency key from the name unless you pass
  `idempotency_key`. The derivation is identical in the TypeScript SDK, so a
  retry can use either SDK without creating a second sandbox.

A repeated `create("py312", name="example-user")` is therefore a **get-or-create**: the
same sandbox comes back (its `access_token` only on the first call), not a
second sandbox and not a 409 — v2 has no "409 on duplicate name". This is
permanent behavior of `name=`. The exact semantics, all server-side:

- **Region-scoped.** Reusing a key with a different regional API endpoint can
  create a second sandbox; use the same `region` and API endpoint for retries.
- **Exact.** `create("py312", name="example-user", resources=Resources(cpu=2))` followed by
  `create("py312", name="example-user", resources=Resources(cpu=8))` is a 409, not a silent replay of the
  2-CPU sandbox. Change the arguments and you need a new name or an explicit
  key.
- **Released on delete.** Delete the sandbox and `create(..., name="example-user")`
  makes a new one. A failed sandbox keeps its key until you delete it (the
  delete releases the key at once, before the sandbox is gone): until then,
  repeating the named create at the same regional API endpoint raises
  `SandboxTerminalStateError` again instead of making a replacement. A change
  to any create option other than `wait_seconds` and `create_timeout_seconds`
  gives 409; an explicit
  `idempotency_key` wins over the name-derived key. Use the error's `sandbox_id`
  to inspect or delete it.

`find_by_name(name, region=…)` returns **all** sandboxes carrying that exact `name`
label, newest first, as a tuple (names are not unique); `destroyed`/`destroying`
ones are left out. It is the one list method that is not a single page. It reads sandbox search with an exact `name` label match.
A named `region` returns only the sandboxes in that region (the region a create
with the same `region` lands in); omitting it, or `"local"`, searches every
region. A new sandbox
appears in search shortly after its create, so a lookup right after a
create can miss it — the get-or-create below stays safe, because the repeat
create derives the same key and returns the same sandbox. A deployment
without search raises `SearchNotConfiguredError` (501). Together:

```python
existing = d.v2.find_by_name("example-user")
sandbox = existing[0] if existing else d.v2.create("py312", name="example-user")
# Two callers racing on an empty result still get ONE sandbox: both creates
# use the same name and arguments, so the second is a replay of the first.
```

On `AsyncDaytona` the same pattern uses `await`:

```python
existing = await d.v2.find_by_name("example-user")
sandbox = existing[0] if existing else await d.v2.create("py312", name="example-user")
```

## What you get

### Follow build logs

`images.build()` returns the submitted `Image` without waiting for the build.
Follow its output with `images.follow_build_logs(image.id, on_logs=...)`, or
just wait for the result with `images.get(image.id, wait="ready", timeout=...)`:

```python
from daytona.v2 import BuildLogInterruptedError, ImageBuilder

image = d.v2.images.build(ImageBuilder.from_dockerfile("FROM python:3.12\nRUN python -V\n"), name="my-worker")
try:
    result = d.v2.images.follow_build_logs(
        image.id,
        on_logs=lambda chunk: print(chunk, end="", flush=True),
        timeout=600,  # seconds; zero/None adds no observation deadline
    )
    print(result.status, result.reason, result.output_complete)
except BuildLogInterruptedError as error:
    print("Observation interrupted; last checkpoint:", error.cursor)

# For an existing sandbox's build:
result = d.v2.get("sandbox-id").follow_build_logs(
    on_logs=lambda chunk: print(chunk, end="", flush=True),
)
```

`on_logs` is required. Optional `on_event` receives a typed `BuildLogEvent`
union (`event.type` selects the variant), including states, gaps and source
unavailability. Without it, each of these diagnostics reaches `on_logs` as one
`[build logs: <type>]` line carrying the event's fields, the same line in the
TypeScript SDK; it is meant for reading, so pass `on_event` to handle the
events in code. An image can be followed by its id or its name, except an image
named `search` (the name of the search route), which is followed by its id.
Either callback may be a plain function or return an
awaitable, which is awaited before the next event (on `AsyncDaytona`). Build
failure is a result, not a connection error. `output_complete` describes the
requested cursor-to-end interval; gaps keep it false even after reconnection.
`sandbox.build_logs()` remains a one-shot string of currently retained output,
using the same discovered URL as the follower (`await sandbox.build_logs()`
on `AsyncDaytona`). One-shot reads reject responses exceeding 2 MiB of
received body bytes with `BUILD_LOG_PROTOCOL_ERROR`, rather than silently
truncating them.

A deadline in a state event is server execution metadata, not a client abort:
the follower still drains final output and waits for `done` with reason
`deadline`. Your `timeout` remains an independent observation limit.
`request_timeout` bounds discovery, one-shot reads, and error-response bodies,
including after headers arrive; it does not limit a healthy live log stream.
Each live stream uses a connection of its own, so a long observation never
holds up the client's other requests.

Pass `cursor=...` to resume a saved checkpoint. Automatic reconnects preserve
partial UTF-8 characters; a fresh follower starting mid-character can emit a
replacement character. Persist consumed output and its event cursor together
if you need application-level restart safety. Callback exceptions stop without
retry, since their side effects may already have happened. A timeout,
cancellation or keyboard interrupt closes the observation, not the build.
Source changes never restart from zero automatically. Unavailable output is
reported as an `unavailable` event; queued builds continue to be observed
until completion or a deadline. An event kind a later API adds is skipped
(it does not move the cursor). An HTTP error of the first request, such as
`NotFoundError` for an unknown image, is raised as that typed error rather
than as `BuildLogInterruptedError`.

Cancelling the task that awaits `follow_build_logs` propagates as ordinary
`asyncio.CancelledError`, so timeouts and task groups keep working. On
`Daytona`, `sandbox.follow_build_logs(...)` and
`d.v2.images.follow_build_logs(...)` block until the build finishes, and a
keyboard interrupt is surfaced as `BuildLogInterruptedError` with
`code="BUILD_LOG_CANCELED"` so the last checkpoint remains available.

### Image build history

Each build is one run of an image's Dockerfile on a dedicated builder. An
image reports its newest build as `image.last_build` (`None` for an image that
was not built from a Dockerfile, such as a registry import or a platform
image), and `images.list_builds(image)` returns one page of its builds, newest
first, by the image's id or name; `images.iter_builds(image)` walks every page:

```python
for build in d.v2.images.iter_builds("my-worker"):
    print(build.id, build.status, build.cause, build.duration_seconds, build.error)
```

`status` is `running`, `succeeded` or `failed`. A failed build's `cause` says
who caused it: `build_command`, `build_deadline` or `image_too_large` (the
Dockerfile or the image size), or `platform`; a build that failed because of
the platform is not charged (`billable` is `False`). `charge_status` says
where the build's charge stands. A value a later API adds reads `"unknown"`,
with the API's value on `raw_status`, `raw_cause` or `raw_charge_status`.
Where the API serves image search, `images.list()` reads `last_build` from
the search index, so it can briefly lag a build that just started or ended;
elsewhere `images.list()` and `images.get()` read it at once. A value that is
one image's id and another image's name is ambiguous: `list_builds` and
`iter_builds` raise `BadRequestError` (400, `BAD_REQUEST`), so pass the id.

### Surface overview

- **`Daytona` client** (sync) and **`AsyncDaytona`** (async) — sandbox
  lifecycle through `d.v2`: `create`, `get`, `list`, `iter`, `start`,
  `stop`, `pause`, `resume`, `restart`, `delete`. Both expose the same
  methods; the examples above use the sync form.
- **Sandbox search** — `d.v2.list(cursor=, limit=)` returns one page
  without filters, and `d.v2.iter(cursor=, limit=)` walks those pages. Where
  the deployment serves search, lists (sandboxes, images and snapshots) read
  it and are eventually consistent: an item just created may be
  missing, and `get()` reads it at once. They fall back to the plain list routes only
  where search is not served (`501 SEARCH_NOT_CONFIGURED`, or `404` from an
  older API); a `503 SEARCH_UNAVAILABLE` is raised, never a fallback. `d.v2.search(...)` queries
  the eventually consistent, all-region search API (`GET /sandboxes/search`)
  and carries every filter: `states`, `sandbox_class`, `region`, `labels`, `persistent`,
  `name_prefix` / `id_prefix`, resource/timestamp bounds, `sort`, `order`, ...
  An omitted filter (or `None`) selects everything; an empty `states`,
  `sandbox_class` or `region` list, or empty `labels`, is a `BadRequestError`.
  `persistent=True` selects persistent sandboxes; `False` selects ephemeral
  sandboxes, and omitting it (or `None`) leaves both kinds.
  `states` takes the SDK's sandbox states (`states=["started", "paused"]`);
  `"unknown"` is not searchable. `region` takes region IDs; a region that
  contains other regions (a geo group, or `earth`) matches every region inside
  it, and an unknown region is a `BadRequestError`. Timestamp filters are `created_start_at` /
  `created_end_at`, `updated_start_at` / `updated_end_at`, and
  `last_activity_start_at` / `last_activity_end_at`; starts are inclusive and
  ends are exclusive. The query text `q` is matched word by word: a sandbox
  matches when any word of `q` is a word of its name or image reference
  (whole words, no prefix matching: use `name_prefix` / `image_ref_prefix`),
  and a `q` shaped like a sandbox id also matches that sandbox. Results come
  in `sort` / `order` order (creation time, newest first, by default), not by
  relevance. Search, and `find_by_name()` with it, can lag a create,
  delete or label change by a few seconds: a sandbox just deleted can still
  appear, and one just labelled can still miss a label filter.
  `d.v2.search_iter(...)` takes the same filters and walks every page of the
  result (`limit` is the page size), with `iter()`'s page retry and
  `page_cursor` resume.
- **`Sandbox`** (sync) / **`AsyncSandbox`** (async) — a handle with
  `fork()`, `wait()` and the `process`, `fs`, `git`, `interpreter`,
  `pty`, `ports`, `volumes`, `docker`, `mcp` and `computer_use` namespaces.
  Sandbox handles borrow the client's shared transport; they do not need
  closing.
- **Network policy** (Linux, macOS and Windows sandboxes; the API rejects
  unsupported sandbox configurations) — create-time `network_policy` on
  `create`, `create_from_build`, `create_macos` and `create_windows` (a full-snapshot restore
  and `sandbox.fork()` inherit the source sandbox's policy), plus
  `sandbox.get_network_policy()`,
  `sandbox.update_network_policy(network_policy=..., if_match=...)`, and
  `sandbox.reset_network_policy(if_match=...)` over `GET|PUT /sandboxes/{id}/network-policy`.
  Responses expose desired vs applied state, the latest quoted ETag, pending or
  failed apply state, and the `applied_start_id` of the sandbox start that last
  applied the policy. Writes are full
  replacement only; reset is an explicit JSON `null`; the SDK does not auto-GET
  or auto-retry around stale `If-Match`. Pass `if_match` exactly as the last
  read or update returned its `etag` (an opaque, quoted string): a stale one
  raises `PreconditionFailedError` (412). The SDK refuses an empty `if_match`,
  or one that is not printable ASCII or has leading or trailing spaces, with
  `BadRequestError` (400) before sending; the API answers 400 for some other
  malformed values (`'"bogus"'`, for one). Domain allow-lists imply default-deny:
  omitting `block_all` while setting `allow_domains` lets the API normalize it
  to `true`, while an explicit `block_all=False` is rejected locally with
  `NETWORK_POLICY_DOMAINS_REQUIRE_BLOCK_ALL`. A non-empty `allow_cidrs` needs
  `block_all=True` or `allow_domains`: without them the policy is open and
  ignores `allow_cidrs`, so the SDK refuses it locally. `block_all=True` with
  `allow_cidrs` and no `allow_domains` is the CIDR-only mode, which is **not a
  DNS exfiltration boundary**: DNS A lookups for any name are still sent to
  DNS resolvers and only answers inside `allow_cidrs` come back, so a sandbox can
  carry data out in the names it looks up. When lookups must be contained, set
  `allow_domains` — `allow_domains=[]` resolves no tenant name (a domain list,
  even an empty one, also denies TCP 80/443 to `allow_cidrs` unless the name is
  listed); `block_all=True` with no allow list refuses every lookup except
  platform-managed names. `outbound_proxy={"url": ..., "credentials_secret": ...}`
  (`OutboundProxyInput`) sends the sandbox's web egress through an HTTP or
  HTTPS forward proxy on create and on `update_network_policy`;
  `credentials_secret` names a project secret holding `username:password`
  (sent to the proxy, never into the sandbox) and needs an `https` URL, which
  the SDK checks before sending; an empty one means no credentials. The
  secret's `allowed_domains` must include the proxy host (`["*"]` for an IP
  address host), or the API refuses it.

  On macOS, use `network_policy={"outbound_proxy": {"url": "https://proxy.example.com", "transparent_tcp": True}}`
  on `create_macos` or `update_network_policy` to send all outbound TCP through
  the proxy, including SSH and database connections. Other traffic, including
  UDP, is blocked. DNS returns stand-in addresses; the proxy resolves the real
  addresses. Port 80 is for HTTP and port 443 requires TLS with a server name,
  so SSH on 443 closes. Enabling this mode ends open connections. Omit the
  allow lists and `passthrough_domains`, and omit `block_all` or set it to
  `True`. Use an existing reservation where `reservation.software is not None`
  and `"outbound_proxy_transparent_tcp" in reservation.software.features`.
  You cannot attach volumes. These limits also apply to copies of disks that
  received stand-in addresses, even after opting out.

  **An update replaces the whole policy.** Omitting `transparent_tcp` turns
  it off, even if you keep the proxy. Keep `block_all=True` to continue
  blocking direct connections; omitting both opens direct access. Omitting
  `outbound_proxy` (or passing `None`) removes the proxy. The policy reads it back as
  `outbound_proxy` (`OutboundProxy`, with the normalized URL; `None` when
  egress is not proxied). The proxy works on Linux and macOS where support is
  enabled. If removal on macOS raises `ConflictError` with code
  `MACOS_OUTBOUND_PROXY_REMOVAL_REQUIRES_STOP`, stop a persistent sandbox,
  read its current policy and ETag, then retry the removal. An ephemeral
  sandbox cannot stop; create a replacement without the proxy. Adding a proxy
  raises `BadRequestError` (400) when macOS proxy support is disabled, or
  `ServiceUnavailableError` (503) when the outbound proxy feature is disabled.
  `passthrough_domains` lists entries of `allow_domains` whose HTTPS
  connections on TCP port 443 are relayed without TLS termination: HTTP on them is not
  inspected and secrets are never substituted on them. Passthrough routes by
  the TLS server name alone, so a destination that shares a TLS endpoint with
  other hosts can be used for domain fronting: treat an entry as an allowance
  for that server name, not an HTTP host restriction. Omitted or empty
  terminates every allowed domain. The API refuses an entry that is not in
  `allow_domains` or that overlaps an attached secret's allowed domains, and
  answers 503 where no capacity in the region supports it yet. The policy
  reads them back as `passthrough_domains` (empty when none).
- **Runtime-managed sandbox secrets** (supported Linux sandbox configurations)
  — `sandbox.get_secrets()` and `sandbox.replace_secrets(secrets=[...], if_match=...)`
  over `GET|PUT /sandboxes/{id}/secrets`.
  Responses expose desired secret names, desired/applied revisions, the quoted
  ETag, the apply `status` (`pending`/`applied`/`failed`) with its `error`, and
  capture metadata. `SandboxSecretsInfo.bindings` lists each attached secret
  with the environment variable it is injected under, as a tuple of
  `SandboxSecretBinding` (a frozen model exported from `daytona.v2`, with `name`
  and `env`), in the order of `secrets`; it is empty when none is reported,
  which is also what an API that does not report bindings gives. Writes are full replacement only,
  use caller-supplied `If-Match` (the same ETag rules and errors as the network
  policy), and never send or return secret values. Replacement takes names
  or `{"name": ..., "env": ...}` attachments, and so does the `secrets` option of
  image and build creates, which macOS creates accept too (a snapshot restore
  takes none; only the runtime reads and replacement above are Linux-only). An `env` alias other than the
  secret's name needs server support for aliases.
- **Platform namespaces** — `d.v2.images`, `d.v2.snapshots`, `d.v2.volumes`,
  `d.v2.secrets`, `d.v2.registries`, `d.v2.reservations`, `d.v2.mac_models`.

### Account

The client also reads what the credential can see about its project and
organization:

```python
key = d.v2.current_api_key()      # name, masked display parts, project, organization,
                                  # permissions, expiry and last use; never the token
budget = d.v2.get_project_budget()  # the project's monthly spend budget (read:spending)
limits = d.v2.get_limits()          # the organization's limits and usage (read:limits)
actions = d.v2.list_audit_actions() # the actions the audit log records, per target type
```

`get_limits()` defaults to the API key's own organization; with `jwt_token`
authentication pass `organization_id=`. A `limit` of `None` means unlimited,
except on the deprecated sandbox and storage counts, where the limit is not
returned.
An unset budget comes back with its limit, period and spend fields `None`. On
`AsyncDaytona` await each call.

### Sandbox metadata and helpers

Every fetched sandbox exposes its metadata, read-only:
`labels`, `cpu` / `cpu_max` (cores; 1 core = 2 vCPUs; a macOS core is one Mac CPU),
`memory_mib` / `memory_max_mib`, `disk_mib` / `disk_max_mib` (integer MiB),
`sandbox_class` / `raw_sandbox_class`, `region`,
`persistent`, `kvm`, `spot`, `spot_evicted_at`,
`lifecycle_policy`, `forked_from`, `user`, `error`, and the `created_at` / `updated_at` /
`started_at` / `stopped_at` timestamps (aware `datetime`s; network policy is read through `get_network_policy()`),
and `ssh_gateway_host` / `ssh_gateway_port`, the SSH gateway of the sandbox's region (reported by
`get()` / `refresh_data()`; list and search items may omit it, and a `create*()` / `fork()` handle has
none until a read, so call `refresh_data()` first): connect with
`ssh -p <port> '<sandbox id>#<token>@<host>'` and a token from `create_access_token(operations=["ssh"])`.
Update it with methods such as `set_labels()` and reload it with
`refresh_data()`. A handle from `create*()` holds only what the create response
carries (id, name, state, image, reservation and, when reported, the lifecycle
policy) plus what the request fixed (`sandbox_class`, `region`, an `img_` / `snap_`
id you passed) until something reads the sandbox. After checking the response
for terminal failure, a create returns with no
wait and no read when its response already reports the sandbox started (the
usual case), when `wait_seconds=0`, or when the server's hold and any retry time
used up a finite `wait_seconds`; otherwise it waits as every wait does (see
[How waits work](#how-waits-work)).
Call
`refresh_data()` before reading `cpu`, `memory`, `disk`, their limits,
`labels` or any other field the response does not report. Until then they are
`None` (unknown), with `labels is None` rather than `{}`. A `fork()` handle
holds the fork's detail read, made before its wait (a fork wait decided by a
target event adds none); with `wait_seconds=0`, or when that read fails, it
is the same as a create handle. `state` is
`"unknown"` and `raw_state` is `None` before a status is known. A class this SDK does not know reads as
`sandbox_class == "unknown"` with the API's value in `raw_sandbox_class`.
`sandbox.access_token` is the sandbox-scoped token the handle authenticates
with (from the create response, a token you pass as
`d.v2.get(id, access_token=...)`, which the handle never replaces, or one it
minted); it is `None` until one is known and never serialized. Toolbox calls
(files, processes, git, ...) are sent this token only, never your API key or
project token: when the handle holds no valid token and cannot mint one, the
call raises the mint's error. The toolbox URL the API returns is used over
`https` only (plain `http` only for `localhost`, `127.0.0.1` and `[::1]`, or
when your API URL itself uses `http`); any other raises `BadRequestError` on
the toolbox call, `fs.presigned_*_url()` and `mcp.endpoint()`, before
anything is sent. Build-context part URLs follow the same rule. A
`toolbox_url` you pass yourself is used as given.

`sandbox.to_json()` returns a `SandboxHandleJSON` (exported from `daytona.v2`):
the handle's metadata as camelCase JSON, exactly what the TypeScript SDK's
`toJSON()` writes for the same sandbox, timestamps kept as the server's
strings, without credentials or URLs. It's a snapshot, not a way back:
reconnect with `d.v2.get(...)` using the sandbox id it carries.

Resource models are frozen, keyword-only dataclasses: for example, images
expose `sandbox_class`, `layer_count` and `bytes`; snapshots expose
`sandbox_class` / `raw_sandbox_class`, `memory_bytes` and `disk_bytes`
(the measured disk size, `None` when not reported);
volumes expose `size_gib`, `used_bytes` and read-only `options`. An image's `source` is a
frozen `RegistryImageSource`, `DockerfileImageSource`, `NamedImageSource` or
`ManifestImageSource`, told apart by `source.type`; a source kind a later API
adds reads as `UnknownImageSource` (`type == "unknown"`, the wire type in
`raw_type`), never as an error. Closed SDK enums map
unrecognized values to `"unknown"` and keep the original in a `raw_…`
sibling. Timestamps are timezone-aware `datetime` values; a budget period
start is a `date`. Collection fields on result dataclasses are tuples,
including `items` on list, search and log pages; mapping fields remain plain dicts.

Use `sandbox.set_labels({...})` to replace the label set (`{}` clears every
label but `name`). A label key must not be empty: `set_labels()`, the
`create*()` methods and `search(labels=...)` refuse one with `BadRequestError`
before any request. The reserved `name` label that `find_by_name()` matches is
kept unless the new labels set it: the sandbox is read first to learn it (one
more request, not atomic with the write), and it cannot be removed. Use `sandbox.entrypoint_logs()` to read the sandbox's
entrypoint-session log as plain text. On `AsyncDaytona` prefix these with
`await`.

Use `sandbox.update_env({...}, unset=(...))` to update the environment
inherited by processes, PTYs and sessions started afterwards. Running processes
keep their current environment, and `unset` removes only values previously set
through `update_env()`, not image-level environment entries. The processes that
inherit these variables can read them: pass credentials for HTTPS APIs as
[secrets](#secrets) instead.

### Sandbox MCP for agent frameworks

Hand an agent an MCP connection limited to one sandbox, not your project API
key. On the sync client call `sandbox.mcp.endpoint(ttl_seconds=900)`; on the
async client await the same call. It returns `daytona.v2.McpEndpoint` with
`url`, bearer `headers`, `expires_at`, and `recommended_timeout_seconds` (660).
Do not log or share the headers.

```python
from agents import Agent, Runner
from agents.mcp import MCPServerStreamableHttp

endpoint = await sandbox.mcp.endpoint(ttl_seconds=900)
async with MCPServerStreamableHttp(
    name="Sandbox MCP",
    params={"url": endpoint.url, "headers": dict(endpoint.headers)},
    client_session_timeout_seconds=endpoint.recommended_timeout_seconds,
    require_approval={
        "always": {
            "tool_names": [
                "sandbox_exec",
                "sandbox_process_kill",
                "sandbox_write_file",
                "sandbox_edit_file",
            ]
        }
    },
) as server:
    agent = Agent(name="Builder", mcp_servers=[server])
    result = await Runner.run(agent, "Run the tests in /workspace")
```

The MCP session lives inside the `async with` block: run the agent there.

Set your framework's tool-approval policy explicitly; tool annotations alone
do not enforce it. Use the recommended timeout rather than a short default.
For `sandbox_exec` or `sandbox_process_logs` waits longer than 45 seconds,
also send an MCP progress token (`_meta.progressToken`) with the tool call and
set `wait_seconds` to the desired wait, at most 600. Without a progress token,
the server keeps its 45-second call deadline whatever the client's timeout. A
command that runs longer returns a `process_id`: follow it with further
`sandbox_process_logs` calls, or stop it with `sandbox_process_kill`.
The helper grants `toolbox:exec` and `toolbox:fs`, selecting all eight sandbox
tools, and no private preview ports. For a narrower connection, mint with
`create_access_token(operations=["toolbox:fs"], ports=[])` (the four file
tools) or `create_access_token(operations=["toolbox:exec"], ports=[])`
(execution and three process tools). Connect with the `url` of an endpoint
from `sandbox.mcp.endpoint()` and the narrower token's `access_token` as the
bearer (`Authorization: Bearer <access_token>`), in place of the endpoint's
headers. The URL does not depend on the token, so mint that endpoint with a
short `ttl_seconds`: its own broader token goes unused. File-only access is
not an isolation boundary inside the guest: an agent can write a script
another process later runs.
Always name those operations, never omit them or grant bare `toolbox` for
MCP: older platforms must refuse rather than forward the connection.

The helper's `ttl_seconds` must be a positive whole number, at most 3,600;
omission uses the deployment's default, normally one hour.
`create_access_token(ttl_seconds=...)` takes a positive whole number of
seconds up to the deployment's cap and refuses a longer one; omit it, rather
than pass 0, for the deployment default. Ask for a new endpoint before
`expires_at` for a longer run: a token cannot refresh itself. The sandbox's
region must serve the Sandbox MCP at its toolbox URL plus `/mcp`; a region
without it answers 403 or 404, and updating this SDK alone cannot enable
it. Resume a paused sandbox with your own
credential before handing it to the agent, unless it is configured to wake
on request.

### Secrets

Environment variables hold their values in plain text inside the sandbox. `env`
on the create methods can be read by any code in the sandbox; `update_env()` by
every process, PTY and session started after it; and the `env` of a process,
session, PTY, code run or interpreter context by that process, session or
context and everything it starts. Anything that code logs or uploads can carry
it too.

For a credential the sandbox's code sends to an HTTPS API, use a project secret
instead. `d.v2.secrets.set()` stores the value (write-only: it is never
returned) with the hosts it may be sent to, and the `secrets` option of
`create()`, `create_from_build()`, `create_macos()`, `create_windows()` and `create_gpu()` attaches
it to a sandbox; a snapshot restore takes none, and a GB10 GPU sandbox takes
neither `env` nor `secrets` yet. Attaching needs the `read:secrets` permission.
Each secret is injected under an environment variable of its own name, or under
one you choose with an alias (`{"name": "GITHUB_TOKEN", "env": "GH_TOKEN"}`),
where the platform supports aliases. That variable holds a placeholder: Daytona
puts the real value in its place only in outbound HTTPS requests to the
secret's allowed domains, so the value never enters the sandbox. Plain HTTP
requests and other hosts do not get it. List only the hosts that need the value
in `allowed_domains`, which must not be empty: `["*"]` lets the value reach any
verified HTTPS host, including one that compromised code in the sandbox
controls.

```python
d.v2.secrets.set("GITHUB_TOKEN", token, allowed_domains=["api.github.com"])
sandbox = d.v2.create("py312", secrets=["GITHUB_TOKEN"])
# Code in the sandbox reads $GITHUB_TOKEN as usual; here the sandbox shell expands it:
sandbox.exec('curl -H "Authorization: Bearer $GITHUB_TOKEN" https://api.github.com/user')
```

On supported Linux sandbox configurations, `sandbox.replace_secrets()` replaces
the secrets attached to a running sandbox (see
[Surface overview](#surface-overview)).

### Secret search

`d.v2.secrets.search(...)` searches secret metadata (never values). Filter with
`q`, `name`, `name_prefix`, or `allowed_domain`; bound creation and update
times with `created_start_at` / `updated_start_at` (inclusive) and
`created_end_at` / `updated_end_at` (exclusive). Use
`sort` (`name`, `created_at`, or `updated_at`), `order`, `limit`, and `cursor`
for ordering and paging. The returned `SearchResult` includes `total` and
`total_relation` (`"eq"` for an exact count, `"gte"` for a lower bound).
With neither `sort` nor `order`, secrets come back by name, ascending; sandbox,
image, snapshot and volume searches (and the `list()` calls that read them)
default to newest first instead. `sort` and `order` default independently, so
`order` alone reverses the default field.

Search is eventually consistent. Use `d.v2.secrets.get(name)` when a secret
must be visible immediately after a write. `secrets.list()` now reads search
first and falls back to the list route only where search is not served.

### Registry credentials

`d.v2.registries` stores the credentials image pulls and builds use to reach
private registries:

```python
d.v2.registries.set("ghcr.io", username="octo", password=token, kind="ghcr")
for registry in d.v2.registries.iter():
    print(registry.host, registry.kind, registry.username)
d.v2.registries.delete("ghcr.io")
```

`list()`, `iter()` and `get(host)` return metadata only: passwords are
write-only and never returned. `set()` replaces the whole credential in one
request, so it takes everything each time: `kind` is required (`basic`,
`ghcr`, `gcr`, `ecr`, or `ecr_role`, whose `username` is an IAM role ARN and
which needs no password), and an omitted `description` leaves the credential
without one.

Daytona Cloud does not serve the single-credential read yet: until it does,
`get(host)` raises `NotFoundError` even for a credential that exists, so find
one with `list()` or `iter()` instead.

### Volumes

Manage volumes with `d.v2.volumes.list()`, `iter()`, `get()`, `create()` and
`delete()`. `create(name=...)` and `get(name, create=True)` let the server
choose the volume's type. Only `create()` takes `type` and `size_gib`: pass
`type="disk"` (sized with `size_gib`) or `type="bucket"` to choose it.
`id_only=True` on `get()` or `delete(name_or_id)`
disables name fallback. `VolumeMount.volume_id` takes the volume's `vol_` id or its name;
`sandbox.volumes.pull()` takes only the id (or UUID). With `id_only=True` a
name is refused with `BadRequestError` (400). A deleted volume can still be
read by its id for a while, but no longer by its name. Deletion returns when the API accepts the request,
not when deletion finishes.

`d.v2.volumes.search(...)` filters with `q`, `name`, and `name_prefix`;
`types` accepts `"disk"`, `"bucket"`, or a sequence of them (any match),
and `statuses` accepts `"ready"`, `"deleting"`, `"error"`, or a sequence.
`imported` filters imported volumes. Bound creation, update and last-use times
with `created_start_at` / `updated_start_at` / `last_used_start_at` (inclusive)
and `created_end_at` / `updated_end_at` / `last_used_end_at` (exclusive). Use
`sort`
(`created_at`, `updated_at`, `name`, `used_bytes`, `last_used_at`, or `size_gib`), `order`,
`limit`, and `cursor` for ordering and paging. The `SearchResult` carries
`total` and `total_relation` (`"eq"` for an exact count, `"gte"` for a lower
bound). Search is eventually consistent, so use
`volumes.get(name_or_id)` for read-your-writes. `volumes.list()` now reads
search first and falls back to the list route only where search is not served.

```python
from daytona.v2 import VolumeMount

volume = d.v2.volumes.get("data", create=True)
sandbox = d.v2.create(
    "py312",
    volumes=[VolumeMount(volume_id=volume.id, mount_path="/mnt/data", subpath="project")],
)
```

`mount_path` is an absolute path with no `..` component. The API normalizes
it (repeated slashes, `.` components and a trailing slash are removed) and
refuses `/`, any path on or beneath `/bin`, `/boot`, `/dev`, `/etc`, `/lib`,
`/lib32`, `/lib64`, `/mnt/scratch`, `/overlay`, `/proc`, `/sbin`, `/sys` or
`/usr`, and one with a control character, with `BadRequestError` (400).

`create_from_build(..., volumes=[...])` accepts the same mounts. To mount an
S3 bucket you own, create a bucket volume for it, then attach it through
`volumes`:

```python
from daytona.v2 import BucketOptions

bucket = d.v2.volumes.create(
    name="corp-data",
    bucket=BucketOptions(
        name="corp-data",
        region="eu-west-1",
        # Two project secrets holding the bucket's keys...
        access_key_secret="AWS_KEY",
        secret_key_secret="AWS_SECRET",
        # ...or, for an AWS bucket, an IAM role instead:
        # role_arn="arn:aws:iam::123456789012:role/daytona-bucket",
    ),
)
```

`BucketOptions` also takes `endpoint` (a non-AWS S3 endpoint), `prefix` and
`path_style`. A role ARN together with the secret names, one secret name
alone, or `size_gib` with a bucket raises `BadRequestError` before any
request. The dashboard and `daytona volume create NAME --type bucket --bucket
BUCKET_NAME --access-key-secret ACCESS_KEY_SECRET --secret-key-secret
SECRET_KEY_SECRET` (both values name project secrets; `--role-arn ROLE_ARN`
replaces the two for an AWS bucket) create the same volume.
`VolumeMount(..., read_only=True)` is supported for bucket volumes; disk
volumes reject it.

`create_macos(..., volumes=[...])` accepts disk volumes read-write. A macOS
sandbox with volumes cannot use `persistent=True`; bucket volumes and
read-only mounts raise `BadRequestError`.

### Pull an attached volume

```python
result = sandbox.volumes.pull(
    "volume-id",
    request_id="refresh-42",
    timeout=5,
)  # wait in seconds; default 30
```

On `AsyncDaytona` use `await sandbox.volumes.pull(...)`.

This is separate from the platform `d.v2.volumes` management service.
The volume ID is the attached volume's `vol_` ID or its UUID. IDs contain 1–128
ASCII letters, digits, underscores or hyphens. `PullVolumeResult` has
`request_id`, `status` (`pulled`, `unchanged`, `pending`, or `unknown`) and
`manifest_id` (`None` when there is none); `raw_status` preserves the server's
status string.
Fractional seconds round down to whole milliseconds, but any positive timeout
waits at least 1 ms. Zero timeout submits a new request, or returns a known
request's last outcome without retrying it; expiry does not cancel accepted
work. A timeout up to 30 seconds is one request the sandbox holds for that
long. A longer one is waited out in rounds of at most 30 seconds with the same
`request_id` while the result is `pending` (a value above 2,147,483.647, about
24.8 days, has no deadline), so no request stays open for the whole wait.
Retry a `pending` result, or a caught `ServiceUnavailableError` /
`RateLimitError`, with the **same request_id** and a timeout above zero. The
SDK never retries an error automatically or generates an identity. Rate-limit errors
expose `request_id` and `retry_after_ms` when supplied by the server.

Availability depends on server support: a server may return
`ServiceUnavailableError`. `unchanged` does not assert that local files
have no edits.

### Create sources

`d.v2.create()` is the fast path: pass a registered image name or an `img_…`
id and the SDK sends one `POST /sandboxes` request with your `wait_seconds` budget.

```python
d.v2.images.pull("python:3.12", name="py312")
linux = d.v2.create("py312", wait_seconds=60)
snapshot = d.v2.create_from_snapshot("worker-after-setup", wait_seconds=60)
```

`create()` and `create_from_build()` can provision a Linux desktop with
`desktop` (`DesktopConfig`): `environment` is `"xfce"` or `"gnome"`, and
`resolution` is 1024×768, 1280×720 or 1920×1080. An omitted member uses the
default, so `desktop={}` gives XFCE at 1280×720. GNOME needs limits of at
least 2 cores and 8192 MiB (XFCE: 1 core and 2048 MiB); lower limits are refused
with `BadRequestError`.

```python
from daytona.v2 import Resources

sandbox = d.v2.create(
    desktop={"environment": "gnome", "resolution": {"width": 1920, "height": 1080}},
    resources=Resources(cpu_max=2, memory_max_mib=8192),
)
sandbox.refresh_data()
print(sandbox.desktop)  # DesktopSettings(environment='gnome', ...)
```

Desktop creates are available only where the deployment enables them;
elsewhere the create raises `FeatureNotEnabledError` (403
`FEATURE_NOT_ENABLED`). `sandbox.desktop` is the desktop the sandbox was
created with (for a restored or forked sandbox, the one captured from its
source). On macOS `sandbox.desktop` is always `None`, even if you set
`desktop.resolution` at creation. Use `sandbox.computer_use.display.info()`
for the live display size.

`sandbox.desktop` is read from every response that carries it: `get()`,
`refresh_data()` and `list()` / `search()` items. It is `None` for a sandbox
without a desktop, and on a `create*()` or `fork()` handle until it is read
(`refresh_data()`), since those responses have no such field. A wait's
batched read omits it and keeps the value the handle has.

`kvm=True` on `create()` or `create_from_build()` creates the sandbox with
nested virtualization: it boots with `/dev/kvm`, so it can run virtual
machines of its own (an Android emulator, a nested hypervisor). Omitted, the
server default (false) applies.

```python
sandbox = d.v2.create("py312", kvm=True)
print(sandbox.kvm)  # True
```

The organization must have kvm sandboxes enabled; otherwise the create raises
`FeatureNotEnabledError` (403 `FEATURE_NOT_ENABLED`). A kvm sandbox cannot be
persistent and cannot have volumes, project secrets, a desktop or a network
policy; the API refuses such a create with `BadRequestError` (400
`BAD_REQUEST`). `sandbox.kvm`
holds the requested value on the `create*()` handle (`None` when the create
left it to the default) and is read from `get()`, `refresh_data()` and
`list()` / `search()` items.

`d.v2.create_from_build()` is the slow path: it builds an anonymous image
first, always waits for that image to become ready, then creates the sandbox
from the image id. The build submission is an ordinary request, bounded by
`request_timeout`; `build_timeout` then bounds only the build wait (seconds;
`None`, `0` or a value above about 24.8 days means no deadline). A failed build (status `failed` or `error`)
raises `ImageBuildFailedError` and a
build that outlasts `build_timeout` raises `ImageBuildTimeoutError` (a
`RequestTimeoutError`); both carry the image's `image_id`, and in both cases
no sandbox exists. Exhausting the create budget while the image is pending,
or finding less than one second left when it is ready, also raises
`ImageBuildTimeoutError` with `image_id` and creates no sandbox.
A timed-out build keeps running: follow, wait on or delete
it by that id. A suspended organization or a project at its monthly budget
refuses a new Dockerfile build (`OrgSuspendedError` /
`ProjectBudgetExceededError`); a bare registry builder is an import, which only
the sandbox create can refuse. The
create then gets the full, independent
`wait_seconds` budget and takes the same keywords as `create()`.

For a Dockerfile build, an explicit positive `create_timeout_seconds` is one
budget for the image's wait for a builder plus the sandbox's wait for capacity.
The build's reported run time is not counted; when the image reports no last
build, the whole image wait counts. The clock starts after the build is submitted and its first status is read. Omitted or `None` leaves the server default, and `-1` the
server maximum, for the sandbox step only. If the image's wait uses up that
budget, `ImageBuildTimeoutError` is raised without creating a sandbox.
An explicit `0` raises `BadRequestError` before build submission, for any builder.
For a bare registry import, only `build_timeout` bounds the image wait; the
full create timeout applies to the sandbox step.

```python
from daytona.v2 import ImageBuilder, Resources

builder = ImageBuilder.from_registry("python:3.12").run_commands("pip install numpy")
sandbox = d.v2.create_from_build(
    builder, resources=Resources(cpu=2, memory_mib=4096), build_timeout=600, wait_seconds=60
)
```

A builder can copy local files into the image. `add_local_file`,
`add_local_dir` and `pip_install_from_requirements` check the path when they
are called and read it when the image is built: the SDK packs the rendered
Dockerfile and the files into a build context and uploads it (up to 1 GiB;
an unchanged builder reuses its earlier upload). A directory's own
`.dockerignore` excludes entries as `docker build` would.

```python
builder = (
    ImageBuilder.debian_slim("3.12")
    .pip_install_from_requirements("requirements.txt")
    .add_local_dir("src", "/app")
    .workdir("/app")
    .cmd("python", "main.py")
)
sandbox = d.v2.create_from_build(builder, build_timeout=600)
```

To build an existing Dockerfile with its directory as the context, pass the
directory to `images.build_from_context()`; it uses `<dockerfile>.dockerignore`
next to the selected Dockerfile when present, otherwise `.dockerignore` at
the context root, the way `docker build` does:

```python
image = d.v2.images.build_from_context("./service", dockerfile="Dockerfile", name="service")
image = d.v2.images.get(image.id, wait="ready", timeout=600)
```

A build that uploads a build context (local files, `build_from_context()`)
needs a region where the platform accepts build contexts; elsewhere it raises
`ServiceUnavailableError` (503) naming the region. To build in a region that
does, pass `region=` to `create_from_build()`, or
`builder_sandbox={"region": "<region>"}` to `images.build()` or
`images.build_from_context()`.

`ImageBuilder.env()` values are literal: the image gets exactly the string you
pass (`$PATH` is not expanded); a blank value, or one with a control character
(such as a newline), is rejected.

`wait_seconds` is the create wait budget in whole seconds (default 60), shared
by capacity retries and readiness. The server holds create for up to its own
short cap, then the SDK waits for the remainder. `wait_seconds=0` disables
retries and skips waiting, but every `create*()` checks the response for
terminal failure first. A response or wait reporting `error`
(wire `failed` or `lost`), `destroying` (`deleting`) or `destroyed` (`deleted`)
raises `SandboxTerminalStateError`, with `operation="create"`, `sandbox_id`,
the public `state`, the observed wire `raw_state` and the server's `reason`.
A sandbox no longer found during the wait raises the same error with state
`destroyed` and no invented wire status or reason (a known sandbox error is
preserved). Use `sandbox_id` to inspect or delete
the failed sandbox. A spent wait budget or another failed state read still
returns the handle: check `sandbox.state` and `sandbox.error` before doing work.
`fork()` is unchanged: it returns the handle even when its wait finds a terminal
state or a missing sandbox. The request itself can also fail, including
`SandboxCreateRequestTimeoutError` and `SandboxCreateConnectionError` (they
carry the idempotency key because a sandbox may exist). Caller cancellation
and unexpected non-SDK errors during the wait still propagate. Retry
those two with their `idempotency_key`; a cancelled create may already have
created a sandbox. `create_timeout_seconds` is the server-side
queue/boot budget in whole seconds (when omitted, the organization's default
queue timeout when one is set, otherwise one day): `-1` asks the server
to apply its maximum, and any other value must be from 1 to that maximum, which
the deployment sets (a day by default); the API refuses `0`, and values above
that maximum, with 400. See [Waiting for capacity](#waiting-for-capacity).

Linux/GPU sizing uses one `resources=Resources(cpu=, cpu_max=, memory_mib=,
memory_max_mib=, disk_mib=, disk_max_mib=)` entry: CPU in cores, memory and disk
in integer MiB from 1 through 2147483647, else `BadRequestError`. A GPU
sandbox holds all its memory from boot: `memory_max_mib`, when given, must equal
`memory_mib` (give both), and the API refuses memory below the GPU type's
per-card minimum with 400 (`gb10` has none and defaults like a CPU sandbox).
Handle JSON exposes integer `memoryMib`, `memoryMaxMib`, `diskMib` and
`diskMaxMib` when the corresponding size is known.
Sizes read back exactly. Inside a Linux sandbox, `nproc` reports the CPU limit
(`cpu_max * 2` vCPUs), while memory can start near the guaranteed `memory_mib` and grow on
demand up to `memory_max_mib`: `/proc/meminfo` and `free` show the memory present
now, and `sandbox.metrics()` reports the limit as the total.
A GPU sandbox holds all its memory from boot; `memory_max_mib`, when given,
equals `memory_mib`.

Pass `persistent=True` to Linux `create()` or `create_from_build()` to keep disk
across stop/start and memory and processes across pause/resume. Omitted or
`None` leaves the server default (`False`); an explicit `False` is sent as such.
Linux stop/start, pause/resume and fork require persistence; forks
inherit it. Delete erases the writable state.

`sandbox.restart(timeout=60)` (or `d.v2.restart(sandbox_or_id, timeout=60)`) stops a running
persistent Linux or Windows sandbox, keeping its disk (not its running
processes or memory), starts it again and waits until it is `started`.
`timeout` is the wait budget in seconds, counted from the
restart's acceptance: 60 by default, and `0` (or a value above about 24.8
days) waits with no deadline; there is no option to return without waiting.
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
  carries the last failure as its cause. A toolbox that answers that the
  sandbox is not running (`SandboxNotRunningError`) or that it failed to
  start (`SandboxStartFailedError`, the answer after a reboot that failed) is
  checked with one read of the sandbox: a state other than `started` (a
  reboot that failed leaves it `error`) raises `SandboxTerminalStateError`
  with the sandbox's reason, else the toolbox's error is raised. A read
  older than the restart (below the version the API answered it with) or
  than one the handle already took is no answer and is not taken: the
  toolbox is asked again at the same half-second pace within the budget,
  and a timeout then carries the toolbox's error as its cause. Any other
  failure is raised at once. The restart's answer is the handle's, as a
  start's is: a read from before it does not bring back an earlier
  `last_error`.
- An answer without a `status` string raises `BadRequestError` (source `SDK`) before
  any wait: it does not say which restart was accepted.
- The start after the stop waits for capacity as `start()` does
  (`queue_timeout_seconds`, `QueueTimeoutError`; see
  [Waiting for capacity](#waiting-for-capacity)). When the server answers
  with the restart's version, observations from before the restart are
  ignored and `start_pending` tells a waiting start from one that ended; the
  rest of this list describes a server that does not.
- For a stop and a start, it counts `started` only after it has seen the sandbox leave it
  (`stopping`, `stopped` or a start state), so the `started` before the
  restart never ends it.
- Each step waits as [How waits work](#how-waits-work) describes; a target
  state the events stream already held when a step began (possibly from
  before the restart) counts only once a fresh snapshot shows it (a live
  event reporting it decides at once), and a held terminal state is
  confirmed by a read like any other.
- Reaching `error`, `destroying` or `destroyed` raises `SandboxTerminalStateError`; so does a
  return to `stopped` or `paused` once the wait has seen the start begin.
- The wait runs out (`RequestTimeoutError`) when the start after the stop is
  refused, or fails before the wait sees it begin, and the sandbox stays
  `stopped` (the reason is in `error`), and when the sandbox stops and starts
  again between two of the wait's observations (reads or events). Reads are
  not always in order: a read that shows a start state before the stop can
  let the `started` before the restart end the wait.
- Refusals: a macOS sandbox, or a GPU sandbox that does not run in a virtual
  machine, raises `NotSupportedForClassError`, a sandbox that is not
  persistent, not running or already restarting `ConflictError`, a suspended
  organization `OrgSuspendedError`, and a project at its monthly budget
  `ProjectBudgetExceededError`. `ServiceUnavailableError` (503) means the
  platform could not start the restart or, for a GPU sandbox, that a restart
  is still under way: check the sandbox (its toolbox answers again once the
  reboot is done) before retrying, since a retry reboots it again.

When neither a per-create policy nor a project lifecycle default overrides it,
the platform lifetime timeout pauses persistent Linux sandboxes after 300 seconds;
this is not an idle timeout. Sandboxes with volumes cannot pause or fork (409).
Lifecycle policies support `delete`
everywhere, `stop` for persistent non-GPU sandboxes, and `pause` for persistent Linux and
Windows (on Windows, where pause is enabled for the organization).
A policy deadline (`timeout_at`, `idle_timeout_at`) is the earliest time its
action runs, not an exact time: the platform acts shortly after it passes.

Enable wake-on-request for persistent Linux sandboxes:

```python
sandbox = d.v2.create(persistent=True, lifecycle_policy={"wake_on_request": True})
policy = sandbox.update_lifecycle_policy(wake_on_request=False)
enabled = policy.wake_on_request  # False
```

When enabled, authenticated toolbox, SSH and private-preview requests start a
stopped sandbox or resume a paused one. The request waits up to about 60 seconds for
it to come up. `SandboxWakingError` (`SANDBOX_WAKING`, 503) means it is still
waking: retry the same request. Ordinary sandbox calls are not automatically
retried for this error. `SandboxStartFailedError` (`SANDBOX_START_FAILED`, 409)
means the start failed. Enabling wake-on-request on a create or with
`update_lifecycle_policy()` is refused locally when the sandbox is known not to
be persistent Linux; a snapshot restore inherits the snapshot's persistence,
which the API checks. `False` is accepted for any sandbox.
`lifecycle_policy` is `None` when the handle has no policy; when present,
`to_json()` carries the value in the `SandboxHandleJSON`'s
`SandboxLifecycleJSON` (both exported from `daytona.v2`).

`create_from_snapshot()` inherits the snapshot's
configuration and takes no resources, CPU selectors, environment, volumes,
secrets, network policy or persistence override.

`images.get(id, wait="ready", timeout=120)` and
`snapshots.get(id, wait="ready", timeout=120)` wait for the artifact to
settle (`ready`, `failed` or `error`): they repeat the server's long poll,
each hold at most 60 s (the wait budget governs it, not `request_timeout`),
until it settles, and return it for you to check its status. A budget that
runs out first raises `RequestTimeoutError`; a budget above the timer maximum
(about 24.8 days) waits without a deadline. Without a timeout (omitted or
`0`), one long poll of the server's default length returns what the server
reports. `sandbox.capture_image(name="after-setup")` captures a named,
permanent image from a sandbox; `sandbox.capture_image(idle_expiry_seconds=3600)`
captures an anonymous one that is deleted after that long unused (idle expiry
applies only to anonymous images: passing both is a 400). Wait for either with
`images.get(image.id, wait="ready")`. `sandbox.create_snapshot(name)` captures a snapshot of a running Linux sandbox, memory included. A macOS sandbox cannot be
snapshotted (pausing a persistent one keeps its memory), and the API answers 409 for a
sandbox with an attached volume or whose saved state is unavailable, and for a
snapshot name that already exists. Both need
`write:sandboxes` in addition to `write:images` / `write:snapshots`; without it
they raise `ForbiddenError` (403).

### macOS sandboxes

A macOS sandbox runs on a dedicated Mac reserved by your organization. Create
one with `d.v2.create_macos(image, ...)` (`POST /sandboxes/macos`);
`create()` makes Linux sandboxes.

Set `desktop={"resolution": {"width": 1920, "height": 1080}}` on `create_macos`
to choose the desktop size in pixels: 1280×800 (default), 1600×900 or 1920×1080.
The size applies to screenshots, recordings and mouse coordinates too.
To request any size, even 1280×800, check that the reservation's `software`
is not `None` and `software.features` includes `desktop_resolution`.
Otherwise omit `desktop` to use the default, or choose another reservation.

`image` is a macOS image name
such as `base-macos`. `resources=MacosResources(cpu=, memory_mib=, disk_mib=)` sizes
the sandbox: `cpu` is an integer number of physical cores (at least 4),
`memory_mib` is integer MiB (at least 4096) and `disk_mib` is integer MiB
(at least 81920: the whole sandbox
disk, macOS included); each omitted value uses the Mac model's default size
(`default_size`). Both sizes are at most 2147483647 MiB.
A create from a captured image that omits disk sizing gets the
image's disk size, and a smaller disk is refused. The size is fixed at creation and reported once a Mac takes the sandbox
(`sandbox.memory_mib` and `sandbox.disk_mib`, `sandbox.reservation_id`
for the reservation). `name`, `idempotency_key`, `wait_seconds` and
`create_timeout_seconds` work as on `create()`: a named create derives its
idempotency key from the name and
stamps `labels["name"]`.

Creating a macOS sandbox, starting a stopped or paused one, reserving a Mac or renewing a
reservation, and turning a reservation's auto-renew on require macOS sandbox
access for your organization: without it the API answers `403`
`FEATURE_NOT_ENABLED` (raised as `FeatureNotEnabledError`). Reading sandboxes
and reservations, turning auto-renew off, `pause()` and `resume()` do not require
this access.

Find available regions and their regional API endpoints with `daytona region list`.
Use `d.v2.mac_models.catalog(region="<region>")` or
`daytona mac-model list --region '<region>'` to discover available Mac models
and current prices. Replace `<region>` and `<model>` in the examples with
values from these catalogs. When using a regional API endpoint, set
`DAYTONA_V2_API_URL` before creating the client. Against an API that does not
serve the region, `create_macos` raises the API's `ConflictError`; the SDK
does not send the create anywhere else.

A sandbox without a size uses the model's default sandbox size:

```python
from daytona.v2 import MacosResources

d.v2.create_macos("base-macos")
# Or choose resources explicitly:
d.v2.create_macos("base-macos", resources=MacosResources(cpu=4, memory_mib=8192, disk_mib=102400))
```

A reservation reserves one physical Mac of a named model. Set CPU, memory,
and disk sizes when creating each sandbox. `d.v2.mac_models.list()` lists each
model's resources, sandbox disk space, `max_sandboxes`, and `default_size`,
the size that omitted values use. The disks and disk volumes of the sandboxes
on one Mac at once must fit its `sandbox_disk_mib`.
Reserve a Mac, then create a sandbox using the model's default size:

```python
reservation = d.v2.reservations.create(region="<region>", model="<model>")
d.v2.create_macos("base-macos", region="<region>", reservation=reservation.id, persistent=True)
```

Stop and pause need a persistent sandbox (`persistent=True`), which keeps its
disk and machine across stop and start, and its memory across pause and
resume. A start can run on any Mac of the organization; after a start on a
different Mac, iCloud asks the user to sign in again. Delete erases the disk.
A reservation end or a Mac failure stops a persistent sandbox that has started
and never deletes it; a Mac failure can lose its most recent writes. An ephemeral sandbox ends
with its reservation, or with its Mac when that Mac fails.

`reservation` picks the Mac reservation. Omitted, the sandbox goes on any reservation of your
organization in the region with room for its size, or, when none has room and
your organization's auto-reserve setting is on, the server buys a reservation of the
cheapest model that fits. `reservation="new"` always buys such a reservation for the
sandbox (`auto_renew` and `model`, the Mac model to buy instead of the
cheapest that fits, are accepted only here). `ca_certificates` (at most 4
PEM strings) adds CA certificates that processes the sandbox's daemon starts
trust through the CA bundle variables (`SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`,
`NODE_EXTRA_CA_CERTS`, ...), as does the platform's egress proxy for the
sandbox's upstream connections; apps that use the macOS system trust store do
not trust them; `sandbox.ca_certificate_fingerprints` reads back their
SHA-256 fingerprints. A reservation ID targets that
reservation. Acceptance does not reserve room; the sandbox can wait for room
or time out. Reservations are billed per period, whose length the catalog
reports (`MacPrice.period_seconds`, and `MacReservation.period_seconds`);
`periods` buys or renews several at once, up to the region's
`max_reservation_periods` in the catalog. A reservation can be bought per term
instead, with `term_days` (1 or 30 days, priced per model in the catalog's
`MacPrice.term_prices`; automatic renewal adds one term of the same length,
and `MacReservation.term_days` reports it); without `model`,
`reservations.create()` reserves the region's default model and never upgrades
an unavailable model to another one.

`d.v2.mac_models.catalog(region=...)` (`GET /mac-catalog`) shows, per model,
how many Macs a purchase can reserve now (`available`, advisory) and the
`price` of one reservation (`None` when pricing is unavailable in the region).
`reservations.create_bulk()` reserves several Macs of one model in one
request: all of them, or none if fewer are free or fit under the organization's
Mac reservation limit, unless `min_count` accepts fewer. A purchase at that
limit raises `LimitExceededError` (a `RateLimitError`) with `limit ==
"max_mac_reservations"`. A bulk purchase raises it when fewer than `min_count`
fit under the limit, which is checked first, and `ConflictError` with code
`NO_MAC_AVAILABLE` when fewer than `min_count` Macs are free. Every purchase
and renewal carries an idempotency key; pass your own so a retry after a lost
response neither reserves more Macs nor pays for a second period:

```python
catalog = d.v2.mac_models.catalog(region="<region>")
batch = d.v2.reservations.create_bulk(
    region="<region>", model="<model>", count=3, idempotency_key="nightly-macs"
)
print(f"reserved {batch.reserved} of {batch.requested} Macs")
d.v2.reservations.renew(reservation.id, idempotency_key=f"renew-{reservation.id}-2")
```

The dashboard's desktop view opens the Mac's screen through your authenticated
dashboard session. Click once in the desktop before typing, because macOS
drops keys for the first few seconds of each connection. Customers cannot end
a Mac reservation before its 24-hour period.

Without a reservation to use, a macOS create fails with `ConflictError` and
`code == "NO_ACTIVE_RESERVATION"` (or `NO_FREE_SLOT` when no reservation has room
for the size; `MAC_DISK_FULL` when the reservations with room have no free disk
space; `AUTO_RESERVE_LIMIT_REACHED` when auto-reserve holds its maximum number
of reservations; or `NO_MAC_AVAILABLE` when buying a reservation, with `reservation="new"`
or through auto-reserve, finds no fitting Mac in the region). Buying a
reservation when the organization holds its Mac reservation limit raises
`LimitExceededError` with `limit == "max_mac_reservations"` instead.
`MAC_DISK_FULL` never buys a reservation. `RESERVATION_UNAVAILABLE` means that
the Mac of the reservation you named isn't starting sandboxes at the moment. It
has nothing to do with the size, so a smaller sandbox does not help. Create
without `reservation` to use another of your Macs, or name another reservation.
Starting a stopped or paused macOS sandbox
(`start()`) uses its disk and size on any Mac of the organization; it answers
`NO_FREE_SLOT` when no Mac has space for its size and `MAC_DISK_FULL` when the
Mac with space is low on free disk space. With no live Mac
reservation in the region and auto-reserve on, the start buys one, so it can
fail as a create that buys one does. This includes `LimitExceededError` with
`limit == "max_mac_reservations"`, reservation conflicts
(`AUTO_RESERVE_LIMIT_REACHED`, `NO_MAC_AVAILABLE`) and charge failures
(`INSUFFICIENT_BALANCE`, `CHARGE_FAILED`). With auto-reserve off, no live
reservation in the region instead raises `NO_ACTIVE_RESERVATION`. A start, `fork()` or
`capture_image()` answers `ConflictError` with `code == "DISK_NOT_READY"` while
the sandbox's disk is not ready yet; retry later. Reservations report `model`,
`capacity`, `resources_used`, `origin` (`explicit` or `auto`), `auto_renew`
and `renewal_error`; `reservations.update(id, auto_renew=...)` changes renewal
on a live reservation. `software` tells the `version`, `build_sha` and `built_at`
of the software on the reservation's Mac, and in `features` the create options
that Mac supports (`network_policy`, `ca_certificates` and others), which can
differ between your Macs. A create that names the reservation and uses an option
that is not listed is refused. An option this release does not know reads
`unknown` there and keeps its name in `raw_features`. `software` is `None` when
the reservation is not active, when its Mac is offline, and when the API does not
report it.
A Mac that has just stopped reporting can still show its last report.
An organization over its Mac reservation limit, after a plan downgrade for
example, keeps every Mac until the end of the period it paid for, but the
reservations above the limit do not renew: their `auto_renew` turns off and they
end at the end of that period. `reservations.renew()` of such a reservation
raises `LimitExceededError` with `limit == "max_mac_reservations"`.

`pause()` and `resume()` work on persistent macOS sandboxes. `pause()` saves
the sandbox's memory on its Mac and waits for `paused`; `resume()` puts the
sandbox in `assigned` and waits for `started`. A paused sandbox keeps its
memory on its Mac. With auto-renew on, it keeps its reservation renewing;
otherwise the sandbox is stopped, with its disk, before the reservation ends.
Once that reservation is ending, `resume()` raises `ConflictError` with
`code == "NO_ACTIVE_RESERVATION"`: the memory is on that Mac, so another
reservation cannot take the sandbox over; after the end, `start()` starts it
under another reservation. After a resume,
`sandbox.mac_boot_mode` reports how the sandbox resumed; `sandbox.error`
provides error details when available.

A macOS `fork()` copies the disk only: omit `memory` or pass `memory=False`
(`memory=True` answers `NOT_SUPPORTED_FOR_CLASS`). A fork of a running macOS
sandbox boots with a fresh machine identity; a fork of a paused or stopped
one rests `stopped`. `fork(wait_seconds=…)` (default 60; `0` returns once
accepted) waits for `started` for a running source, and `stopped` for a paused
or stopped source. If the budget expires first, it returns the handle even
though the fork has not reached that state; check `fork.state`. For a running
source, `fork.wait()` keeps waiting for `started`; for a paused or stopped
source, use `fork.wait(until="stopped")`.

### Windows sandboxes

`d.v2.create_windows(image, ...)` (`POST /sandboxes/windows`) creates a Windows
sandbox from a Windows image name or `img_…` id. `resources`, `env`, `labels`,
`ports`, `secrets`, `spot`, `persistent`, `lifecycle_policy`, `network_policy`,
`region`, `name`, `idempotency_key`, `wait_seconds` and
`create_timeout_seconds` work as on `create()`; there is no `volumes`, `user`,
`desktop`, `kvm`, `cpu_arch` or `cpu_type`.

```python
from daytona import Daytona
from daytona.v2 import Resources

d = Daytona()
sandbox = d.v2.create_windows(
    "<windows-image>", resources=Resources(cpu=2, memory_mib=8192), persistent=True
)
print(sandbox.exec("hostname").stdout)
sandbox.delete()
```

`cpu_max` is at most 16 cores, which is also the default. With
`persistent=True` the disk survives `stop()` and `start()`. A lifecycle policy
can stop a persistent Windows sandbox, and pause it where the organization has
Windows pause enabled; `wake_on_request` is Linux only. The API refuses a
network policy's `outbound_proxy` and `passthrough_domains` with
`BadRequestError`. While domain rules are not available on Windows sandboxes, it
also refuses `allow_domains`, and any network policy together with `secrets`. An
operation a Windows sandbox
does not support raises `NotSupportedForClassError` (409).

Windows sandboxes must be enabled for the organization; otherwise the API
answers `403` `FEATURE_NOT_ENABLED` (`FeatureNotEnabledError`).

### GPU sandboxes

`d.v2.create_gpu(image, ...)` (`POST /sandboxes/gpu`) creates a sandbox with
GPUs passed through, from a registered image name or `img_…` id. `gpu_type`
picks the type: a `GpuType` (`from daytona.v2 import GpuType`;
`GpuType.GB10`, `GpuType.H100`, `GpuType.RTX_PRO_6000`, `GpuType.T4`), any other type name
as a string (sent unchanged), or a list of them in order of preference; omitted, the platform's
default type is used. `gpu_count` is the number of GPUs (default 1). The API
checks types and counts and answers `BadRequestError` naming the valid
values. `resources`, `env`, `labels`, `ports`, `volumes`, `secrets`, `user`,
`lifecycle_policy`, `network_policy`, `region`, `name`, `idempotency_key`,
`wait_seconds` and `create_timeout_seconds` work as on `create()`.

GPU sandboxes are never persistent: `stop()`, `start()` and `pause()` do not
apply to them, a lifecycle policy that stops or pauses is refused, and there
is no `persistent`, `spot`, `cpu_arch` or `cpu_type`. Delete a GPU sandbox
when you are done with it.

```python
from daytona import Daytona
from daytona.v2 import GpuType

d = Daytona()
sandbox = d.v2.create_gpu("img_abc", gpu_type=GpuType.GB10, region="<region>")
print(sandbox.exec("nvidia-smi").stdout)
sandbox.refresh_data()
print(sandbox.sandbox_class, sandbox.gpu_count, sandbox.gpu_type)  # linux 1 gb10
sandbox.delete()
```

`GpuType.GB10` is a whole NVIDIA DGX Spark. The API currently refuses a GB10
create whose `gpu_count` is not 1, whose `gpu_type` lists GB10 beside another
type, or whose image was not imported from a registry (`d.v2.images.pull(...)`),
and a GB10 sandbox takes no `env`, `secrets`, `user`, `ports` or `volumes`
yet. A Spark runs one sandbox at a time: when every Spark in the region holds
one, the create raises `ServiceUnavailableError` (503), which is retryable;
retry after one is deleted.

The handle a create returns has `sandbox_class` `None` until a read reports
the class (`refresh_data()`, or a read made by its wait). The SDK does not guess
it, because it can depend on the type: `"gpu"` for passed-through cards, while
a GB10 sandbox is expected to report `"linux"`, as the platform runs a DGX
Spark sandbox as a Linux sandbox. One SDK check uses the class: a sandbox of
class `"gpu"` cannot be forked, so a waiting `fork()` reads the class first
when it is not known and refuses `"gpu"`, while `fork(wait_seconds=0)` sends
the request unchecked and the API decides. `gpu_count` is `None` until a read
reports it, and `0` is a reported count, which Linux and macOS sandboxes may
report; a DGX Spark sandbox reports `1`. `gpu_type` is the type the sandbox
was placed on, as a string (`"h100"`, or `"gb10"` for a DGX Spark; with a
preference list, the type it got), which compares equal to the `GpuType`
member (`sandbox.gpu_type == GpuType.GB10`); a type this SDK does not list is
kept as reported. It is `None` until a read reports it, for a sandbox without
GPUs, while a GPU sandbox is not yet placed on a machine, and when the API
reports an empty type. Search filters
by class with `sandbox_class="gpu"`.

Some GPU capacity is offered only in a region that contains other locations:
`daytona region list --class gpu` (`GET /regions`) lists the regions that
declare GPU support, plus any that declare no classes, which may run any; a GPU
create can name one of these whose AVAILABLE is `true`, and that region's row
in `GET /gpu-catalog` covers only the locations inside it that have no row of
their own.
`sandbox.region` is the region the sandbox reports,
read from the create response as soon as `create_gpu()` returns (an API that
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

`sandbox.exec()` is the root alias of `process.run()`. `process.run()` executes
a command and returns a `ProcessResult`: `stdout`, `stderr`, `output`, the log
frames it read them from (`logs`), and how the process ended (`reason`,
`exit_code`, `signal`). `exit_code` and `signal` are set only when the sandbox
reported them; `reason` is always set (`"unknown"` with the value on
`raw_reason` for one this release does not know). `run()` reads the output
back from the process log, so its `keep_logs=` takes `"on_exit_ttl"` (default)
or `"until_cleanup"`, not `"none"`. It returns no handle to write to, so it
refuses `stdin="open"`: use `start()` for a process that reads stdin.

Once the process has ended, `run()`, `session.run()` and `interpreter.run()` /
`sandbox.run_code()` read its log a page at a time. That read ends at the
log's end or at a position it has already read, and stops at 4,096 pages or
256 MiB of frame data, far above what a sandbox keeps of one process's log:
past either it raises `PayloadTooLargeError` (413, `PAYLOAD_TOO_LARGE`, source
`SDK`) rather than return part of the output. Read such a log with
`ProcessHandle.logs()` a page at a time, or follow it with `stream_logs()`. A
result whose `reason` is `"timed_out"` reads at most eight pages instead. A
PTY connection that reads the log of a process that ended before it opened
stops at the same limits, after its first page, with the same error.

`run()`, `session.run()` and `ProcessHandle.wait()` wait in rounds: the
sandbox holds each request for at most 30 seconds (its read is bounded at 35
seconds), however long the `timeout=` (or with none), so a network path that
drops long, quiet connections costs one round, which the wait retries, not the
whole wait. The request that starts the process is never
retried: when it fails, the process may already be running.

With `AsyncDaytona`, cancelling the task that awaits `run()`, `session.run()`
or `ProcessHandle.wait()` ends the call: the request in flight is closed and
nothing more is sent. After `task.cancel()` or a task group's cancellation,
`asyncio.CancelledError` propagates; when an `asyncio.timeout()` block expires,
the block raises `TimeoutError`. It stops the SDK, not the process: one
that started keeps running in the sandbox until it exits or its
`execution_timeout` stops it. To be able to stop it, `start()` it and `kill()`
the handle.

`process.start()` (and `session.start()`) sends `keep_logs="on_exit_ttl"`
unless you pass another value: the sandbox keeps the record and log for a while
after the process exits; `"until_cleanup"` keeps them until the process is
deleted, and `"none"` keeps no log. `process.start()` returns a detached
`ProcessHandle` with `logs()`,
`stream_logs()`, `wait()`, `write_stdin()`, `close_stdin()`, signal-aware `kill()`,
`delete()` and `resize()`. `write_stdin()` is for exec and PTY handles only,
`close_stdin()` (EOF) for exec handles only: on a PTY the sandbox answers
`BadRequestError` (400), so write
`"\x04"` (Ctrl-D) to end a PTY's input instead (that works in the terminal's
default canonical mode at the start of a line; a raw-mode program reads the
byte as data). `stream_logs()` yields one `StreamLogEvent` per server
event of a supported type (an event of another type is skipped), each
carrying its resume `cursor`, and stops after the `eof` event: `StreamLogFrameEvent` (a
`LogFrame` on `.frame`), `StreamLogStateEvent` (the process ended),
`StreamLogWarningEvent` (older frames were evicted) and `StreamLogEofEvent`;
a stream error raises its typed error. The sandbox ends the stream with
`eof`, so an iteration that ends normally has the whole log; a stream cut
short, or one that ends without `eof`, raises `ConnectionError`: call
`stream_logs(cursor=...)` again with the last event's cursor. `timeout=` is the
caller wait budget **(seconds)**, and `timeout=0` means wait unbounded.
With `encoding="base64"`, `logs()` and `stream_logs()` return each frame's
`data` as standard padded base64, which `base64.b64decode()` decodes.
`execution_timeout=` is the process deadline **(seconds)** for server-managed
runs that support one (omitted or `0`: no deadline); `kill(escalate_after=)` is in seconds too, at most
600, and `escalate_to=` needs it. Signals are bare names (`"TERM"`, not `"SIGTERM"`; `kill()` matches them
case-insensitively), in `kill()` and in what `wait()` and `get()` report.
`kill()` sends `TERM` by default, which an interactive shell (a PTY's default
shell, from `pty.start()` with no command) ignores: stop one with `signal="HUP"` or `"KILL"`, or
pass `escalate_after=` to follow `TERM` with `KILL`.

Handles come from the SDK, never from a constructor: `handle.to_json()` returns
a `ProcessHandleJSON` (the sandbox and process ids, plus the process `kind`
when it is known; the same JSON the TypeScript SDK writes), and `sandbox.process.connect(value)` reconnects it, or a
bare process id, on any worker without a request. Reconnected `kind='code'`
handles remain replay/control handles (`logs()` / `wait()` / `kill()`), not a
way to recover a parsed `InterpreterResult` on another worker.

`pty.start(command=None, *, terminal=TerminalSize(cols=..., rows=...), ...)`
starts an interactive terminal (80×24 when `terminal` is omitted; `cols` and
`rows` are 1 to 65535; a Windows sandbox refuses more than 32767) with `TERM=xterm-256color` unless `env` sets `TERM`; it also
takes `cwd`, `env`, `name`, `tag`, `user`, `shell`, `login`, `stdin` (default
`"open"`), `execution_timeout` and `keep_logs` (default `"until_cleanup"`).
`pty.attach()` takes the same arguments and also connects to the terminal,
returning a `PtyConnection` (`AsyncPtyConnection` on `AsyncDaytona`, whose
methods are awaited; `connection.handle` is the started process) that
delivers the terminal's output from its start (what it wrote before the
connection opened included; with `keep_logs="none"` the sandbox drops the log
when the process ends, so the output of one that ends before the connection
opens is not delivered). `handle.attach()` connects to a running PTY with live
output only; `handle.attach(cursor=...)` first replays the output after a log
cursor (from `logs()` or `stream_logs()`). `connection.read()` returns the next
output bytes and `b""` once the terminal closes (`for chunk in connection`
iterates them), `write()` sends text or bytes, `resize(cols, rows)` resizes
the terminal, and `close()` (or leaving `with` / `async with`) disconnects without stopping
the process. A read raises `ConnectionError` when the connection is lost or
the cursor is refused; a `write()` after the connection has ended (the
terminal closed, the connection was lost or `close()` was called) raises
`ConnectionError` without sending, and once the client is closed
`ClientClosedError`. A refused connection raises the process's own error
where there is one (`ProcessNotFoundError` for a process that does not exist).

```python
with sandbox.pty.attach() as terminal:
    terminal.write("echo hello; exit\n")
    for chunk in terminal:
        print(chunk.decode(errors="replace"), end="")
```

On `AsyncDaytona`:

```python
async with await sandbox.pty.attach() as terminal:
    await terminal.write("echo hello; exit\n")
    async for chunk in terminal:
        print(chunk.decode(errors="replace"), end="")
```

`pty.list()` is the PTY-only view of `process.list(kind="pty")`, and
`pty.delete(id)` kills then cleans up that PTY record.

On `AsyncDaytona`, `process.start()` returns `AsyncProcessHandle` and methods
that return results require `await`.

### Sessions

Create a `Session` for one persistent shell. Commands run one at a time, in
order; `cd`, exports and functions carry over. Set `cwd` and `env` at creation,
not on individual commands. The context manager deletes the session and its
commands on exit:

```python
with sandbox.process.create_session(cwd="/tmp", env={"CI": "1"}) as session:
    session.run("export BUILD_MODE=test")
    result = session.run('echo "$BUILD_MODE"', execution_timeout=600)
    command = session.start("sleep 300")
    command.kill(signal="INT")  # Stops this command; the session survives.
    print(session.get().cwd)  # The shell's current directory.
```

With `AsyncDaytona`, use `await sandbox.process.create_session()`, `async with`,
and await `AsyncSession` network methods. `timeout` bounds the caller's wait;
`execution_timeout` stops the command without ending the session (both seconds);
a command that has not stopped 5 seconds after its timeout ends the session
instead of blocking it.
Use `session.to_json()` (a `SessionJSON`) and
`sandbox.process.connect_session(identity)` to reconnect without a request. `process.list(kind="session")` lists sessions;
`process.list(session_id=session.id)` lists their commands. Sessions survive
pause/resume but not a sandbox stop/start (pause, resume and stop need a
persistent sandbox; see [Waiting for lifecycle states](#waiting-for-lifecycle-states)). In dash, BusyBox `sh` and mksh, an interrupt leaves only the
innermost shell function or sourced file; bash and zsh leave the whole command
(bash older than 4.4, macOS's `/bin/bash`, only when no DEBUG trap is set).

### Tags

Group independently started processes with an optional `tag`, a safe identifier
of 1–128 characters using ASCII letters, digits, `.`, `_` and `-` (not `.` or
`..`):

```python
await sandbox.process.start("python -m api_server", tag="job-123")
await sandbox.process.start(argv=["node", "worker.js"], tag="job-123")
shell = await sandbox.process.create_session(cwd="/tmp", tag="job-123")
await shell.run("nohup sleep 600 &")  # Commands inherit the session's tag.

await sandbox.process.list(tag="job-123")
killed = await sandbox.process.kill_all(tag="job-123")
# Returns once everything the kill covered has stopped. The tag can be reused.

handle = await sandbox.process.start("./start-server.sh")  # Backgrounds a server, exits.
await handle.wait()
await handle.kill()  # Linux with process containment: also stops the server.
```

These examples use `AsyncDaytona`; omit `await` with `Daytona`. Tags also work
with `process.run()`, `sandbox.exec()` and `pty.start()`. A tag is immutable;
session commands inherit it, and interpreter code executions cannot be tagged.
`ProcessInfo.tag` exposes it. A session created with a tag is itself a tagged
process: `kill_all()` ends its shell along with its commands, and the session
cannot run more commands. `kill_all()` keeps records and logs and returns
the ids of the tagged processes that were running, or had running descendants,
when it began; survivors of deleted or expired records are killed too but not
listed. Its `timeout` is in seconds (more than 0 and at most 60, fractions
allowed, default 10). A tag or timeout outside those rules raises
`BadRequestError` before any request. `ProcessKillIncompleteError` means the
timeout expired before all work stopped, and retrying is safe. A start racing the kill either precedes it
and is killed, or starts afterwards and keeps running.

Linux and Windows support tags, filtering and tag-wide kills. macOS supports
tags and filtering only: `kill_all()` raises `UnsupportedOperationError`, as it
does on sandboxes without process containment. On Linux with containment,
`kill()` also stops detached descendants (`setsid`, `nohup`, double fork) and
survivors of an exited process; macOS `kill()` is unchanged. Tags can be reused
immediately after `kill_all()`.

### Files

All sandbox filesystem paths are absolute strings starting with `/`; relative
paths are refused locally with `BadRequestError`, and so is `~` (paths are
never expanded: write `/home/<user>/notes.txt`, not `~/notes.txt`). Local upload/download paths
may be relative. Path lists must be sequences of strings, not a bare string.
`write_text()` requires a string; `write_bytes()` and `write_many()` accept
bytes-like buffers, including `bytes`, `bytearray` and `memoryview`.

A recursive remove or a search over a large tree can take longer than
`request_timeout`. `remove()`, `grep()`, `glob()`, `replace()` and `chmod()`
therefore take a keyword `timeout=` that replaces `request_timeout` for that
call. It is in seconds; `0`, or a value above 2,147,483.647 (about 24.8 days),
means no limit. A negative, non-finite or boolean value raises
`BadRequestError` before any request. A timeout ends the call, not the work in
the sandbox.

`read_text` / `write_text`, `read_bytes` / `write_bytes`, `upload_file()` /
`download_file()`, bulk `read_many` / `write_many`, `remove()`, `grep()` (file
contents) / `glob()` (entry names), `watch_dir()` for directory watches, and
`presigned_download_url` / `presigned_upload_url` for direct transfers. The
platform mints the link; `expires_in_seconds` (default 3600) must be between 1
and `SIGNED_FILE_MAX_TTL_SECONDS` (7 days) — links always expire.
`sandbox.rotate_signing_key()` retires every pre-signed URL minted so far;
new URLs use the new key, which is never
returned to the client. `list()`, `grep()`, `glob()` and `replace()` return one
`ListResult` page (of `FileInfo`, `FileMatch`, path strings and
`ReplaceResult`; read them from `.items`); these methods have no
page-draining iterator and take no cursor argument. `grep()` and `glob()` run
as the sandbox user and return a `FileSearchResult`, a `ListResult` whose
`skipped` tuple lists the absolute paths below the root that user cannot read
(not searched; at most 1000); only an unreadable root raises
`FileAccessDeniedError`. `glob()` matches the base name of every entry it
walks, directories and the root included, with `*` and `?` only (no
character classes or braces); `list(path, depth=...)` accepts a depth of 1 to
32. `read_text()`
decodes strictly as UTF-8 and keeps a leading byte-order mark; content that is
not valid UTF-8 raises `TextDecodeError` naming the path, so read such a file
with `read_bytes()`. `TextDecodeError` is a `BadRequestError` and also a
`UnicodeDecodeError` (so `except UnicodeDecodeError` and `except ValueError`
catch it) with the decoder's `encoding`, `object`, `start`, `end` and `reason`;
the decoder's own error is its `__cause__`.

`move(source, destination, timeout=None)` moves or renames a file or
directory. `timeout=` **(seconds; `0`, or a value above 2,147,483.647 (about
24.8 days), means no limit)** replaces `request_timeout` for that call, which
a move to another file system (a copy in the sandbox) can outlast; a negative,
non-finite or boolean value raises `BadRequestError` before any request. The
SDK does not retry a move that timed out or failed (only a 401, which the
sandbox refuses before moving anything, is re-sent once with a fresh token),
and a timeout ends the call, not the move: it may still be running, or have finished, so check the
destination before moving again.

`watch_dir(path, on_event, *, recursive=False, on_overflow=None, on_exit=None)`
calls `on_event` for each change (a `FilesystemEvent`; `timestamp_ms` is Unix
milliseconds; `type` is `"create"`, `"write"`, `"remove"`, `"rename"`,
`"chmod"` or a kind a later sandbox adds, passed through as its string). Callbacks may be plain or coroutine functions; they run one at
a time and are awaited. A failing `on_event` or `on_overflow` ends the watch
with that error, which `exit_error` / `wait_for_exit()` report and `on_exit`
receives; a failing `on_exit` is ignored. A watch whose stream drops ends with
`ConnectionError`. `on_exit` runs exactly once for a watch `watch_dir()`
returned; a failure before the watch starts (a refused connection, an HTTP
error, a stream that ends before `start`) is raised from `watch_dir()` and
does not call it. `stop()` returns once a callback that is already running,
and `on_exit`, have finished; no event queued behind that callback is
delivered, even when a blocking synchronous callback holds a backlog.

To stop a watch from an event, signal the code that holds the handle (an
`asyncio.Event`, or a `threading.Event` with the synchronous client) and call
`stop()` there; this works in every case. As a shorthand, after a direct
`await watch_dir(...)` a callback (or `on_exit`, or a task it started) can call
`stop()` on the returned handle itself: callbacks are held until `watch_dir()`
has returned its handle. When `watch_dir()` runs inside another task
(`asyncio.gather`, `asyncio.create_task`, or `asyncio.wait_for` on Python
3.10–3.11), or with the synchronous client, the first events can reach the
callback before the caller holds the handle.

With the synchronous `Daytona` client the callbacks run on the SDK's
event-loop thread. There a callback may call its own watch's `stop()` (which
returns without waiting), `wait_for_exit()` and `exit_error`. Any other
synchronous SDK call, including another watch's methods, raises a
`DaytonaError` (source `SDK`, no code), which ends the watch.

`read_bytes()`, `read_text()`, `read_many()` and the computer-use recording
`download()` hold the whole response in memory: they take
`max_response_bytes=` to replace the client's cap for one call (`None`, the
default, keeps the client's configured cap, 1 GiB unless set; `0` means no
limit; any other value, a negative, fractional or oversized number, a
boolean or a string included, is a `BadRequestError`). For large files, or content from a sandbox you don't trust, use `download_file()`, which streams to disk
with progress and cancellation (for a recording, pass its `file_path`, not its
id).

`read_many(paths)` reads each path once and returns one entry per path, in
`files` or in `errors`, under the path as you passed it (a Windows sandbox's
backslash spelling is mapped back to it); a file that fails while it is sent
is in `errors` only. A response that answers a path that was not asked for,
answers a path twice (other than a file followed by its error), leaves one
out, has a part without a name or with malformed headers, or carries data after
its end raises `BadRequestError`.

`upload_file()` streams a local regular file in chunks (a directory raises
`BadRequestError`), reports `on_progress(bytes,
total)`, accepts `cancel=` via any event-like object with `is_set()` (anything
else raises `BadRequestError` before the transfer starts), and can
set `atomic=True` to write through a temp file + rename. Without `atomic=True`
the upload writes the destination in place, so a cancelled or failed upload
can leave it truncated; use `atomic=True` when readers must see either the old
file or the whole new one. A `threading.Event`
stops an upload or download as soon as it is set, from any thread, even while
the transfer waits on the network (on CPython 3.10 to 3.15; elsewhere, and for
`Event` subclasses, it is checked every 50 ms). Any other object, an
`asyncio.Event` included, is checked every 50 ms while the transfer waits. `download_file()`
streams to a unique temp file in the destination directory, renames it on
success, reports progress with `Content-Length` when the server sends it, and
removes that temp file on error or cancellation; a `local_path` that is a
directory, or a symbolic link to one, raises `BadRequestError` before the
transfer starts (a download that is already cancelled raises
`TransferCancelledError` first); any other symbolic link is replaced by the
downloaded file, which takes the permissions of the link's target when that
resolves to a regular file (a link that does not resolve gives the mode of a new
file). `write_bytes()`,
`write_text()`, and `write_many()` also accept `atomic=True`. Only with
`atomic=True`, on a filesystem that cannot rename atomically, do
`write_bytes()` / `write_text()` / `upload_file()` raise
`AtomicUploadUnsupportedError`; `write_many(atomic=True)` keeps its
partial-success contract and reports those entries in the returned `errors`
(the failure message names the file and the atomic-rename limitation).

### Interpreter

`sandbox.run_code()` is the root alias of `interpreter.run()`. Runs without an
explicit context share one per-language interpreter state inside the sandbox,
and that state's `env` is fixed when it is first created (a later run with a
different non-empty `env` raises `UnsupportedOperationError`). Pass `isolated=True`
for a throwaway run or use `create_context(language=..., context_id=None,
cwd=None, env=None)` / `connect_context()` / `list_contexts()` for an
independent named context. Select a context with `run(..., context=...)`: a
handle, its `to_json()` identity (an `InterpreterContextJSON`) or a context
id with `language=`.
A context's `run(code, *, cwd=None, timeout=None)` takes no `env`: set it when
the context is created. A context's working directory is fixed when it is
created too: a run's `cwd` sets it only for an `isolated=True` run and for the
context-free run that starts the language's shared state; against a context
that already exists, a `cwd` other than the context's own directory raises
`UnsupportedOperationError` and the code does not run (create a context with
`create_context(cwd=...)` for another directory). If an explicit named
context vanished, `interpreter.run(..., context=...)` / `context.run()` surface
the typed `SessionNotFoundError`; recreate the context yourself and decide what
to rerun. `timeout=` is enforced client-side **(seconds)** and covers the
whole run. Time queued behind another run in the same context counts: a run
whose budget runs out while queued returns a result with
`process.reason == "timed_out"` without starting. The setup requests (creating
an `isolated=True` run's throwaway context, then submitting the code) are
bounded by the budget left: one that outlives it raises `ClientTimeoutError`,
and an isolated run whose context creation used up the budget raises
`RequestTimeoutError` without running the code (both 408, `REQUEST_TIMEOUT`;
the throwaway context is deleted, best effort, either way). When the budget
runs out during the run, the SDK interrupts the kernel (like ^C) and waits up
to about 15 more seconds for the run to stop before returning the interrupted
result, so a run can take up to about 15 seconds longer than `timeout` (up to
about 25 when an older sandbox cannot take the interrupt at once and the SDK
keeps retrying it). A run already submitted to the sandbox but interrupted
before it reached its kernel (the kernel still starting, or the run waiting in
the sandbox behind a run from another client) ends at once with `process.reason == "signaled"` and does
not run; a TypeScript or JavaScript kernel that ignores the interrupt for 10
seconds is killed, and the run normally ends `signaled` with the kernel's
state lost (it can still return `timed_out` when the sandbox is slow to clean
up the killed kernel).
Cancelling the task that awaits a run (`AsyncDaytona`) closes the request in flight without
interrupting the kernel, so code that started keeps running there; a run
waiting behind another in the same context leaves the queue without starting.
Results are split into `results[]`, `logs{stdout,stderr}`,
`error`, and `process`. That rich result shape comes from the interpreter run
path itself; reconnecting a serialized code-process handle later does not
recreate it.
Each rich output (a plot, an HTML table, a large `execute_result`) is one
entry of `results`, up to 32 MiB; a larger one is left out and reported like
the outputs below. One whose log was cut short (a run that
timed out before its whole log was read, or a log the sandbox no longer holds
from the start) cannot be decoded: it is left out of `results` and reported
with a `RuntimeWarning`. When the sandbox no longer holds the start of the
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
  `allow_domains`. That is any Python other than CPython 3.9 to 3.14 on glibc or
  3.11 to 3.13 on musl, a free-threaded build, and a Python on an image with
  glibc older than 2.26.

A macOS sandbox still installs the kernel on the first run of a language,
which takes a few seconds longer: Python installs `ipykernel` from PyPI
(`pypi.org`, `files.pythonhosted.org`) unless the image's Python already has it
and its `venv` module, and TypeScript / JavaScript download Deno from
`dl.deno.land` unless `deno` is on the image's `PATH`. A macOS sandbox whose
network policy blocks those hosts needs an image whose Python has `ipykernel`
and `venv` and that has `deno` on its `PATH`, or those domains in
`allow_domains`.

When the kernel cannot be installed or started, the code does not run and
`run_code()` raises `KernelUnavailableError` with the sandbox's setup
diagnostic:

```python
from daytona.v2 import KernelUnavailableError

try:
    sandbox.run_code("print(1)")
except KernelUnavailableError as error:
    print(error.message)  # ... cannot install ipykernel (is PyPI reachable from this sandbox?) ...
```

A kernel that stops during a run returns the output produced so far with
`result.process.reason == "lost"`; its state is gone. Context-free runs start a
new kernel on the next run. An explicit context has ended: every later run in
it, including one already waiting behind the lost run, raises
`SessionEndedError` (410, `SESSION_ENDED`) until you delete the context and
create it again:

```python
from daytona.v2 import SessionEndedError

try:
    context.run("print(state)")
except SessionEndedError:
    context.close()
    context = sandbox.interpreter.create_context(language="python")
```

### Git

`add()`, `restore()` and `reset(files=...)` require a sequence of string
pathspecs, not a bare string. Repository paths and pathspecs may remain relative;
the filesystem's absolute-path rule does not apply to git.

`clone()`, `pull()` and `push()` use a dedicated **30-minute** remote-operation
deadline by default, and each accepts a per-call `timeout=` override
**(seconds)**: one total deadline for the whole request (`0` means no limit,
as for every timeout).
`clone()` also accepts `depth=` for shallow clones and
`insecure_skip_tls=True` for one clone operation. `pull()` and `push()` accept
`branch=` and `remote=`; `push()` also accepts `set_upstream=True`.
`commit(path, message, *, author=..., email=...)` keeps the identity fields
keyword-only. Pass `allow_empty=True` to create an empty commit when Git would
otherwise refuse it. `status()` returns a `GitStatus`; `history()`,
`list_remotes()` and `list_branches()` return one `ListResult` page of
`GitCommit`, `GitRemote` and branch-name items. A clone, pull or push
`timeout=` bounds the whole request. `delete_branch(path, name)` is a safe
deletion: an unmerged branch raises `ConflictError`; pass `force=True` to
delete it anyway. Expected git failures raise typed errors:
`GitAuthFailedError` (401), `GitRepoNotFoundError` and
`GitBranchNotFoundError` (404), `GitBranchExistsError` (409), and
`ConflictError` for an unmerged branch, a checked-out branch or a checkout
that would overwrite local changes.

The other operations: `init(path, *, bare=False, initial_branch=None)`,
`add_remote(path, name, url)`, `reset(path, *, mode=None, target=None,
files=None)` (`mode` is one of `mixed`, the default, `soft`, `hard`, `merge`
or `keep`), `restore(path, files, *, staged=None, worktree=None,
source=None)`, and `get_config(key, *, path=None, scope="global")` /
`set_config(key, value, *, path=None, scope="global")`. `history()` returns
the whole log, newest first, in one page; there is no paging.

`pull()` is fast-forward only: when the histories have diverged it fails
instead of merging. With neither `branch=` nor `remote=` it pulls the
checked-out branch's configured upstream; otherwise it pulls the checked-out
branch from `remote=` (default `origin`), and `branch=` must name the
checked-out branch, else `BadRequestError`. `push()` pushes `branch=` (default:
the checked-out branch) to `remote=` (default `origin`). `remote=` names a
remote configured in the repository (see `list_remotes()` / `add_remote()`),
not a URL. The SDK sends `username=`
and `password=` as given, but the sandbox uses credentials only as a pair: with
just one of them the git operation runs without credentials.

A timeout, or cancelling the task that awaits the call, ends the SDK's wait,
not the operation in the sandbox: a clone that
times out can keep running and leave its destination directory behind, and a
retry into the same path then fails because the destination is not empty.
Clone into a new path, or remove the old one first.

### Ports, computer use

`ports` owns both listener discovery and preview exposure:
`list()`, `is_in_use(port)`, `expose(port, public=...)` (also changes the
visibility of an exposed port), `preview_link(port)`,
`signed_preview_link(port, expires_in_seconds=...)`,
`expire_signed_preview_links()` (expires every signed preview link of the
sandbox, on every port), paginated `list_endpoints(...)`, and
`iter_endpoints(...)`. The sandbox daemon's ports 2280, 2281 and 22220 are
never preview ports: `expose()`, `preview_link()`, `signed_preview_link()` and
`create_access_token(ports=...)` refuse them with `BadRequestError` before any
request.

A visibility change takes effect immediately on event delivery; at most 30 s
if an event is missed.
To skip the preview warning page when a headless browser opens a preview URL,
send `{PREVIEW_WARNING_SKIP_HEADER: PREVIEW_WARNING_SKIP_HEADER_VALUE}` (both
exported from `daytona.v2`) with its requests.

Which preview helper to use:

| You want | Call | The URL |
|---|---|---|
| A URL that opens without any credential | `expose(port, public=True)` | `endpoint.url`; anyone who has it can open it, until the port is made private again, `unexpose(port)` removes it, or the sandbox is deleted |
| A private URL your own code calls | `preview_link(port)` | `link.url`, with `link.token` sent in the `X-Daytona-Preview-Token` header |
| A private URL for a browser or tool that cannot set headers | `signed_preview_link(port, expires_in_seconds=...)` | `link.url` carries a token in its hostname; anyone who holds it can open the port until `link.expires_at` (60 s by default) or until `expire_signed_preview_links()` is called |

```python
endpoint = sandbox.ports.expose(8080, public=True)
print(endpoint.url)  # opens without any credential

link = sandbox.ports.signed_preview_link(8080, expires_in_seconds=3600)
print(link.url)  # private: the URL carries a token, valid until link.expires_at
```

A signed link is not credential-free: the URL is the credential. Ports are
private by default, and `preview_link()` returns an empty token only for a port
that is already public.

`computer_use` needs a sandbox where desktop automation is available (an
image with a desktop, where the platform offers it); elsewhere its calls raise
`AddonUnavailableError` (503, `ADDON_UNAVAILABLE`). The
[computer-use example](https://github.com/daytona/clients/blob/main/examples/python/computer_use.py)
starts a desktop, drives it and records it.
`computer_use` stays lifecycle-flat (`status()`, `start()`, `stop()`, `restart()`) and
splits actions into `service`, `mouse`, `keyboard`, `screen`, `display`,
`a11y` and `recording`. An app that reaches the sandbox through its own
transport can decode a status response with
`parse_computer_use_status(body)` (from `daytona.v2`), which returns what
`status()` returns for the same body. `body` is the decoded JSON object
(`response.json()`), not the raw bytes or text. `screen.screenshot()` captures the whole screen or a
`region=ComputerUseRegion(...)`; any of `format=`, `quality=` or `scale=`
returns a compressed image. `a11y.tree(scope="focused")` returns at most 256 levels below
the root (`max_depth`, an integer from 0 to 256, default 256); a deeper UI
comes back cut at that depth with `truncated` set.
`mouse.down()` / `mouse.up()` and `keyboard.down(key=...)` / `keyboard.up(key=...)`
hold a button or key across calls until it is released or the desktop stops
or restarts; release in a `finally` block so a failed step cannot leave it
held. `mouse.click()` takes `clicks` (1 to 10) and `modifiers`, `mouse.drag()`
and `mouse.scroll()` take `modifiers`, and `mouse.scroll()` also scrolls
`left` / `right`.

`recording.stop()`, `get()` and `list()` also return recordings that did not
produce a usable file, so check before using one. A recording is final once
`end_time` is set (`stop()` always returns a final one); until then it is live,
whatever its `status` (`duration_limit_reached` and `size_limit_reached` are
also reported while a limit-ended recording is being finalized). A final
`completed`, `duration_limit_reached` or `size_limit_reached` recording has a
file at `file_path`; `failed` (the capture ended on its own or produced no
usable output) has none, and `interrupted` (the encoder had to be killed) may
be partial. The vocabulary is open; treat any other value as not usable.
`recording.start()` raises `DesktopNotReadyError` (409) while the desktop is
not ready.

```python
rec = sandbox.computer_use.recording.start(label="demo")
# ... drive the desktop ...
rec = sandbox.computer_use.recording.stop(id=rec.id)
if rec.status in ("completed", "duration_limit_reached", "size_limit_reached"):
    sandbox.fs.download_file(rec.file_path, "demo.mp4")
else:
    print(f"recording {rec.id} ended {rec.status}")
```

### Docker

Docker Engine starts automatically in sandboxes whose image ships it; there
is no create option. `sandbox.docker.status()` returns its state (`ready`,
`starting`, `failed`, `not_present`, `disabled`, `unmanaged`, `deferred` or
`unsupported`), who owns it, a `reason`, and the `process_id` whose logs hold
Docker's output. `sandbox.docker.wait_until_ready(timeout=60)` polls until
the state is `ready` and returns the status. It raises `DockerNotReadyError`
(`error.status`) as soon as Docker settles in a state that cannot become
`ready` (`failed`, `not_present`, `disabled`, `unmanaged`, or `unsupported`), and
`DockerWaitTimeoutError` when the budget **(seconds)** runs out while Docker
is still `starting` or `deferred`, or a status request is still unanswered at
the deadline. `timeout=0`, or a value above about 24.8 days, waits without a
deadline. A Docker failure never
makes the sandbox itself unusable.

Set `DAYTONA_DOCKER_START` in the sandbox env to choose how Docker starts:
`auto` (default; start the image's `dockerd` when it ships one), `entrypoint`
(the image's own entrypoint starts Docker) or
`off` (the platform does not start Docker: the state is `disabled`, or
`unmanaged` with owner `entrypoint` when the image's own entrypoint starts it
anyway). If Docker status is unavailable,
`status()` and `wait_until_ready()` raise `NotFoundError` (404).

Some environment variable names are reserved for the platform, among them
every `DAYTONA_*` name other than `DAYTONA_API_URL`, `DAYTONA_OTEL_ENDPOINT`
and `DAYTONA_DOCKER_START` (`DAYTONA_SANDBOX_TOKEN` included). A sandbox `env`
that sets a reserved name fails the create with `BadRequestError` (400) naming
the key. The SDK itself refuses, before any request, a name that is empty or
contains `=`, NUL, CR, LF or a lone surrogate and a value that contains NUL or
a lone surrogate, in
`create*(env=...)` and `update_env()` alike. `update_env()` refuses reserved `DAYTONA_*` names in the keys it sets or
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

```python
sandbox.exec(
    'OTEL_EXPORTER_OTLP_ENDPOINT="$DAYTONA_OTEL_ENDPOINT" '
    "OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf python app.py"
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
  it, one resumed from a pause taken before it, or one created (`create_from_snapshot()`)
  or forked from a memory snapshot captured before it. Check with `env` in
  the sandbox. A program you opt in sets both variables itself, as above, so
  it is unaffected; to keep another program from exporting, unset them for
  it (`env -u OTEL_EXPORTER_OTLP_ENDPOINT -u OTEL_EXPORTER_OTLP_PROTOCOL …`).
  Booting the sandbox fresh, by stopping and starting it or with
  `restart()`, or capturing the snapshot again, should leave them unset; check
  with `env` afterwards.

This is separate from `otel_enabled`, which traces the SDK's own requests in
your application (for `d.v2`, through the tracer provider your application
configures); it has no effect on code running in the sandbox.

### Waiting for lifecycle states

Use `sandbox.wait(until="started", timeout=120)` to wait for a public
lifecycle state. `until` also accepts a list of states. The default is
`started`, with a 60-second budget; `timeout=0`, or a value above about
24.8 days (the timer maximum), waits without a deadline. Running out raises `RequestTimeoutError`; a terminal state (`destroying`,
`destroyed`, `error`) reached first raises `SandboxTerminalStateError`, with
the observed public state as `error.state` and the wire status as
`error.raw_state`. When the server explains that state, the explanation is
`error.reason` and ends the error message. `error.sandbox_id` identifies the
sandbox for recovery on every operation, even when create returns no handle.
`error.operation` names the call whose wait ended (`"create"`, `"start"`, `"stop"`, `"pause"`, `"resume"`, `"restart"`,
`"delete"` or `"wait"`), and the message reads
`pause did not complete: sandbox <id> is started`.

#### How waits work

Every sandbox wait (`wait()`, the lifecycle methods, and the waits of
`create*()` and `fork()`) follows these rules; the rest of this README points here.

- **A start, resume or restart** that the server answers with the sandbox's
  version ignores every observation older than that version (a read or a
  frame from before the server accepted it), keeps waiting while the sandbox
  says its start is pending (`start_pending`, even when it rests `stopped`),
  and ends when a resting sandbox says its start is no longer pending:
  `QueueTimeoutError` when no runner took it in time (`last_error`
  `QUEUE_TIMEOUT`), else `SandboxTerminalStateError` with its reason. The
  events stream, plain reads and batched reads carry these fields, so such a
  wait is read in the same unheld batches as other waits and raises
  `QueueTimeoutError` as soon as a read shows the timeout, with or without
  the stream. A batched read from a server that omits `start_pending` (or
  sends it as null), or at version 0, is followed by a plain read of that
  sandbox instead.

- **A target state** the sandbox events stream reports ends the wait with no
  further request. When `start()`, `resume()`, `create*()` or `fork()` sees a sandbox reach
  `started`, and the handle knows the sandbox is macOS when that target
  arrives, it then reads it
  once, while budget remains, for its boot mode and reservation (a fork
  that ends `paused` or `stopped` is not read, nor is any target of `wait()`; `start()` or `resume()` on a handle built
  from an id alone knows the class only when a read during the wait reported it). That read can
  change the outcome: when it shows another state, a terminal state no lag
  can show (`destroyed`, `error`, or `destroying`) raises
  `SandboxTerminalStateError`, and any other state (a read behind the event, or a later
  transition) keeps the wait polling under the same budget. When the read
  fails, the observed success stands, unless the client was closed or the
  call cancelled.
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
  show (or the reported one again) raises `SandboxTerminalStateError` with the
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
  raised as it is, end every wait on the report. The caller's cancellation propagates as
  `asyncio.CancelledError`, and the shared read goes on for the sandbox's
  other waits. The create and fork exceptions are described below. A wait
  whose target is `destroyed` (`delete()`) ends on a reported `destroyed`
  with no read, and `destroying` is not terminal for it.
  Confirming reads that fall due within 20 ms of each other for sandboxes on
  one stream (first reads and re-reads alike) go out together as one
  `GET /sandboxes/batch-wait` that is not held, up to 200 sandboxes and
  11,000 bytes of URL-encoded ids per request, each id counted with its
  3-byte `%2C` separator, under the API's 12,288-byte query limit (so fewer
  long ids share one);
  a lone one stays a plain `GET /sandboxes/{id}`. A batched answer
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
- **A spent budget** raises `RequestTimeoutError`, except while a terminal report is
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
- **`create*()`** raises `SandboxTerminalStateError` for a terminal response
  (even with `wait_seconds=0`), a terminal wait outcome or a sandbox no longer
  found during the wait. The error carries `operation="create"` and `sandbox_id`
  for recovery; disappearance is `destroyed` with no invented wire status.
  A spent budget or another SDK state-read error still returns the handle.
- **`fork()`** returns the handle when its wait ends with any SDK error,
  including a terminal state, a missing sandbox, a spent budget or a failed read.
  For both create and fork, cancellation and unexpected non-`DaytonaError`
  failures propagate.

The handle takes a reported error message verbatim (a report without one
clears it); its other fields, the timestamps and lifecycle-policy deadlines
included, stay as of the last read (`refresh_data()` reloads them).

Every wait that reads the server (sandbox waits, `docker.wait_until_ready()`,
`images.get()` / `snapshots.get()` with `wait="ready"` and a positive
`timeout`, the readiness waits of `images.pull()` and `create_from_build()`)
retries a read that fails transiently (no response, a stalled read, HTTP 429
other than `LIMIT_EXCEEDED`, or a 5xx other than 501) with backoff (0.2 s
doubling to 5 s, or the server's retry hint when longer: the error's
`retry_after_ms` / `retry_after_seconds`, else the `Retry-After` header)
within the same budget, and never sooner than the wait's own poll spacing
(for batched sandbox reads 1 s, growing to 2 s as described next; for the
reads after a macOS sandbox was seen reaching `started`, 0.2 s doubling
to 2 s; 0.5 s for Docker; 1 s for image and snapshot readiness). Sandbox waits that no events stream
can decide (the stream off or unavailable) are read together, up to 200
sandboxes and 11,000 bytes of URL-encoded ids per request (each id counted
with its 3-byte `%2C` separator, under the API's 12,288-byte query limit);
successive reads start at least 1 s apart, 2 s while none of their
sandboxes changes, and a read the server held past the next one's start is
followed after that read's lengthening (at most 0.4 s), counted from its
answer. A
429 or 503 with a retry hint holds every such read of the client back until
the hint has passed; one without a hint holds its batch until the next round.
The fallback batch rounds retry a transient failure within the budget; the
confirming reads and the final check's read do not (see "How waits work"). When the budget runs out, its timeout error
carries the last failed read as `__cause__`. A wait without a deadline keeps
retrying until the server answers, the caller cancels or the client is closed
(which ends it with `ClientClosedError`); `images.get()` / `snapshots.get()`
with `wait="ready"` but no `timeout` make a single server-default hold and do
not retry. Any other failure, such as an authentication error, is raised at
once. The one read of an event-stream wait's final check (see
[How waits work](#how-waits-work)) is not retried: a transient failure of it
leaves the wait to time out, with that failure as its cause.

`start()`, `stop()`, `pause()`, `resume()`, `restart()` and `delete()` take `timeout=`
(seconds) with the same default and unbounded form. They wait for
completion: `stop()` returns at `stopped` (at `paused` when it cancels a
resume still waiting for capacity, which the API answers `paused`: the
sandbox keeps its memory), and `delete()` returns at
`destroyed` (a sandbox disappearing during deletion also means completion).
`start()` cold-boots a stopped or paused sandbox from disk, discarding saved
memory and processes. Every call submits start immediately, without first
reading the sandbox or deciding from cached state. It does not skip a running
sandbox, join an existing start, or wait for a stop or pause to settle: the API
decides whether to accept the request, and its typed error propagates unchanged.
Only time spent on refused attempts and retry pauses is deducted from readiness,
independently of each POST's request timeout. With no refusal, the full readiness
budget starts at acceptance.
The wait is the one [How waits work](#how-waits-work)
describes, with one difference: a `started` the events stream already held
before the request may be from before it, so it ends the wait only once the
snapshot of a fresh subscribe (or a live event) shows it. When the API
answers the start without its version, `stopped` and `paused` are no
failures of it: a sandbox that stays in one runs the budget out. When it
answers with the version, a sandbox back at rest whose start is no longer
pending (`start_pending` false) ends the wait: `QueueTimeoutError` when no
runner took it in time, else `SandboxTerminalStateError` with its reason (see
[Waiting for capacity](#waiting-for-capacity)).
To preserve paused memory and processes, call `resume()`
instead; it requires a paused sandbox. This also applies to the client methods
that accept a handle or id.
Client methods accept a sandbox or its id and the same options, for example
`d.v2.stop(sandbox.id, timeout=120)`. They wait as described in
[How waits work](#how-waits-work). A `pause()` that fails (the sandbox returns
to `started`) raises `SandboxTerminalStateError` once that state is confirmed,
as [How waits work](#how-waits-work) describes (without the stream, up to one
30-second held read later). The server decides which
lifecycle actions the sandbox supports: `stop()`, `pause()`, `resume()` and
`fork()` need a persistent sandbox (`sandbox.persistent`), and on one that is
not the API raises `ConflictError` (409). Create one with `persistent=True`
(`create()`, `create_from_build()`, `create_macos()` or `create_windows()`).

`fork(wait_seconds=60)` has its own wait budget; fractions are allowed,
`0` skips waiting, and a value above about 24.8 days waits with no deadline;
the fork's detail read counts against a finite budget. Like create,
fork returns its handle once the fork request succeeded, however the wait
ends. A running persistent Linux source produces a running fork; otherwise
the fork is paused if the source was paused and memory was retained, or
stopped. macOS forks copy only disk: a running source waits for `started`;
a paused or stopped source waits for `stopped`, within the same wait budget.

`fork()`, `capture_image()` and `create_snapshot()` retry only
`SANDBOX_TRANSITION_IN_PROGRESS`, for up to 30 seconds from their first submission.
This window limits new retries; an admitted request keeps its normal request timeout.
This applies to a fork's source still starting, stopping or pausing; image capture
still starting (Linux, Windows) or stopping (macOS); and memory snapshot creation
still starting.
`images.delete()` and `snapshots.delete()` retry the same code, for up to 30
seconds, when the API sends it because the only sandboxes still referencing
the artifact are being deleted (common right after deleting a sandbox). An API
that does not send that code for deletes yet answers a plain `CONFLICT` there,
as it does while a live sandbox still uses the artifact; a plain `CONFLICT` is
raised at once, so retry it after a moment right after deleting a sandbox.
The server's `retry_after_seconds` hint is clamped to 1–5 seconds (1 when absent).
On expiry the last error is raised unchanged. Other conflicts are not retried;
fork's readiness budget starts after submission succeeds.

`sandbox.delete()` and `d.v2.delete(sandbox)` wait until the sandbox is
`destroyed` (a 404 for the sandbox while waiting counts as destroyed; a failed
batched-read request does not). A sandbox with volumes
attached stays `destroying` until the platform has finished with its volumes:
usually seconds, but minutes when a lot of volume data is written at the end,
so give `delete(timeout=600)` a budget that covers it. If that takes too
long, the sandbox reports `error` and the wait raises
`SandboxTerminalStateError`; when the server explains why the deletion did not
finish, that is its `reason`. Such a sandbox can still reach `destroyed`
later. To keep waiting for it, catch the error, pause for a few seconds and
call `sandbox.wait(until="destroyed", timeout=600)`: while the sandbox still
reports `error`, the call raises again at once.

Deleting the image or snapshot immediately afterwards can still raise
`ConflictError` (409) while references are being released. A missing sandbox
during `wait()` raises `NotFoundError`; only `delete()` maps a 404 to
`destroyed`.

## Errors

The package root exports the error hierarchy both namespaces share:
`DaytonaError` and one class per category — `DaytonaBadRequestError`,
`DaytonaAuthenticationError`, `DaytonaForbiddenError`,
`DaytonaNotFoundError`, `DaytonaTimeoutError`, `DaytonaConflictError`,
`DaytonaGoneError`, `DaytonaUnprocessableEntityError`, `DaytonaRateLimitError`,
`DaytonaInternalServerError`, `DaytonaServiceUnavailableError` and
`DaytonaConnectionError`. They catch API errors from `d.v0` and `d.v2` alike,
category for category. One exception: `d.v0`'s transport failures (a refused
connection, a timeout) arrive as v0's plain `DaytonaError`, as in the 0.x SDK,
so catch them with `DaytonaError`, not `DaytonaConnectionError` /
`DaytonaTimeoutError`:

```python
import daytona

try:
    d.v2.get("missing")
except daytona.DaytonaNotFoundError as e:  # also catches a v0 not-found error
    print(e.status_code, e.code)
```

The v2 classes (`from daytona.v2 import NotFoundError, …`) have the same
names as in the TypeScript SDK: `BadRequestError`, `AuthenticationError`
(401), `ForbiddenError` (403), `NotFoundError`, `ConflictError`,
`RateLimitError`, `RequestTimeoutError` (408), `ClientTimeoutError` (the
client's own request timeout), `ConnectionError`, … They expose
`status_code`, `code`, `source` and `trace_id`, and have code-specific
subclasses (`ProcessNotFoundError`, `SandboxTerminalStateError`, …) so you can
catch as narrowly as you need. One subclass is Python's own:
`TextDecodeError`, the `BadRequestError` of `fs.read_text()` on invalid UTF-8,
which is also a `UnicodeDecodeError`. A call into a sandbox that is not running (a
stopped one), through `sandbox.process`, `sandbox.fs`, `sandbox.git` or the
other in-sandbox namespaces, raises `SandboxNotRunningError` (409,
`SANDBOX_NOT_RUNNING`), a `ConflictError`, not `NotFoundError`; its preview
URLs answer 409 too. Start the sandbox and retry. `code` and `source` are open vocabularies: a
code this release does not know is kept as sent and the error is the class for
its HTTP status; `daytona.v2.codes` lists the known codes per source
(`codes.API_ERROR_CODES`, `codes.CODE_STATUS`, `codes.is_known_error_code`, …).
The SDK never follows an HTTP redirect: a 3xx response raises `DaytonaError`
with its `status_code` (source `SDK`).
Import the v2 errors by name rather than with `from daytona.v2 import *`:
`ConnectionError` and `FileNotFoundError` are the SDK's categories and would
shadow Python's built-ins. Version-specific errors are imported from
`daytona.v2` (or `daytona.v0`).

The standard errors' constructors take the message plus keyword-only fields
(`status_code`, `code`, `source`, `trace_id`, …), so tests can build the
errors your code handles. A few specialised errors build their own message
from positional identity arguments instead:
`SandboxTerminalStateError(sandbox_id, state, *, raw_state=None, reason=None, operation=None)`,
`SandboxCreateRequestTimeoutError(idempotency_key)`,
`SandboxCreateConnectionError(idempotency_key, detail)`,
`DockerWaitTimeoutError(status)` (`status` may be `None`) and
`DockerNotReadyError(status)`.
`SandboxTerminalStateError.sandbox_id` is available for every operation;
`operation="create"` covers all create sources.

A request refused because your organization has hit one of its limits (for
example the maximum number of concurrent sandboxes) raises
`LimitExceededError` — a `RateLimitError` that also carries the limit's name
as `limit`, and the counts as `current` and `max` when the refusal reports
them. For the limits Daytona determines for each organization (total and
persistent sandboxes, volumes, images and snapshots) the refusal still names
the limit but leaves out the counts, so `current` and `max` are `None`;
contact support to request a higher one. Other rate-limited requests keep raising plain `RateLimitError`.

Ordinary API requests are not retried: a 429 or 5xx response raises its
error at once, and the only automatic retry of one is the single retry after a
401 that refreshes the credential. Retry yourself where the operation is safe
to repeat. A few specialised paths do retry on their own, within their own
budget: build-context uploads (each part and the completion request, up to 3
attempts each), process waits (a long poll cut by a connection
failure or a client timeout), page walks (`iter()`, below), and the build-log followers and sandbox events
stream (they reconnect). An error's `retry_after_seconds` comes from the
`retry_after_seconds` field of the error body; when the body gives no hint
(neither `retry_after_seconds` nor `retryAfterMs`), a `Retry-After` response
header sets it, in whole seconds rounded up. A client-side timeout ends the SDK's wait, not the
work it started in the sandbox or on the platform.

Every `iter()` (and `ports.iter_endpoints()`) reads a page again after a
transient failure: a dropped connection, or an HTTP 429 (other than
`LIMIT_EXCEEDED`), 502, 503 or 504. A page gets at most three reads, and a
retry waits at least as long as the server's retry hint (the error body's or
the `Retry-After` header); a hint above 10 seconds ends the walk at once,
without a retry. The error the walk itself raises carries `page_cursor`, the
cursor of the page that failed (`None` for the first page): pass it as
`cursor` to the same `iter()` call to resume with that page, after the items
already yielded. Keep your own handling of each item outside the `try`, so
its errors are not mistaken for the walk's:

```python
def all_sandboxes():
    cursor = None
    for attempt in range(3):
        try:
            for sandbox in d.v2.iter(cursor=cursor):
                yield sandbox
            return
        except daytona.v2.DaytonaError as e:
            if attempt == 2:
                raise
            cursor = e.page_cursor  # resume at the page that failed


for sandbox in all_sandboxes():
    handle(sandbox)  # errors raised here are not caught above
```

On a sandbox that is deleted or being deleted, `set_labels()`,
`update_lifecycle_policy()`, `reset_idle_timer()` and the preview-endpoint calls
(`ports.expose()`, `ports.list_endpoints()`, `ports.preview_link()`,
`ports.signed_preview_link()`) raise `ConflictError` (`CONFLICT`);
`ports.unexpose()` and `ports.expire_signed_preview_links()` still work.

## Versioning and releases

See `docs/VERSIONING.md` and `CHANGELOG.md` in the
[repository](https://github.com/daytona/clients).
