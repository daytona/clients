# SDK examples

Runnable examples for the Daytona SDKs (Python `daytona` / TypeScript `@daytona/sdk`).

Each example exists in both languages and uses a Daytona deployment with the same
environment variables (see [Environment](#environment)).

To follow an **existing** build without buffering a transcript, use
[`python/follow_build_logs.py`](./python/follow_build_logs.py) or
[`typescript/follow-build-logs/index.ts`](./typescript/follow-build-logs/index.ts).
Both take two arguments, `image <ID>` or `sandbox <ID>`, and an optional
checkpoint (Python: `--cursor`, TypeScript: third argument). They print output
incrementally, report typed state/gap events separately, and leave the build
running when observation stops.
The `build-logs` examples return build output as text; the followers use live events
and checkpoints. These opt-in followers are not part of the all-examples run:

```bash
PYTHONPATH=python python python/follow_build_logs.py image <ID> [--cursor <CHECKPOINT>]
npx tsx typescript/follow-build-logs/index.ts sandbox <ID> [<CHECKPOINT>]
```

The TypeScript follower targets Node.js, awaits each stdout write to honor slow
readers, and stops observation quietly if a pipe closes early (`EPIPE`).

```
examples/
├── typescript/
│   ├── _common.ts            shared client/env helpers
│   ├── exec-command/index.ts
│   ├── file-operations/index.ts
│   ├── git/index.ts
│   ├── lifecycle/index.ts
│   ├── ci-job/index.ts       opt-in: a sandbox deleted when its job's process exits
│   ├── images/index.ts
│   ├── dynamic-build/index.ts
│   ├── dockerfile-sandbox/index.ts
│   ├── local-files/index.ts   ImageBuilder with local files (Node.js)
│   ├── build-logs/index.ts
│   ├── follow-build-logs/index.ts  opt-in existing-build follower (Node.js)
│   ├── follow-build-logs/output.ts backpressure-aware CLI output helper
│   ├── follow-build-logs/output.test.ts  local output tests
│   ├── examples.test.ts      offline tests (fake client, see test-support/)
│   ├── pagination/index.ts
│   ├── volumes/index.ts
│   ├── secrets-env/index.ts
│   └── computer-use/index.ts  opt-in desktop + recording (needs a desktop image)
├── python/
│   ├── _common.py            shared client/env helpers
│   ├── exec_command.py
│   ├── file_operations.py
│   ├── git_ops.py
│   ├── lifecycle.py
│   ├── ci_job.py             opt-in: a sandbox deleted when its job's process exits
│   ├── images.py
│   ├── dynamic_build.py
│   ├── dockerfile_sandbox.py
│   ├── local_files.py        ImageBuilder with local files
│   ├── build_logs.py
│   ├── follow_build_logs.py   opt-in existing-build follower
│   ├── pagination.py
│   ├── volumes.py
│   ├── secrets_env.py
│   ├── computer_use.py        opt-in desktop + recording (needs a desktop image)
│   └── test_examples.py      offline tests (fake client)
├── volumes_share.{ts,py}     a volume shared between sandboxes (see below)
└── run-examples.sh           run all examples (or `check` them statically)
```

## Example coverage

The examples exercise the V2 SDK surface in both languages.

| Area | Example | Notes |
|---|---|---|
| process | `exec-command` | ✅ `process.run()` plus `interpreter.run()` code execution. |
| files | `file-operations` | ✅ `fs.*` single-file upload, list, search, replace and download. |
| git | `git` | ✅ clone/status/add/commit and branch create/checkout/list/delete (no push or pull: pushing needs a writable remote and credentials). |
| lifecycle | `lifecycle` | ✅ create/get/list/run/delete. |
| process exit action | `ci-job` | Opt-in with `DAYTONA_RUN_PROCESS_EXIT=1`, in a region that offers process exit actions. Starts a job with `process.start()`, arms a `delete` action on its pid (`create_process_exit_action` / `createProcessExitAction`), and waits for the sandbox to be deleted when the job exits; deletes it by hand if the action does not fire. |
| images | `images` | ✅ `images.build(ImageBuilder.fromDockerfile(...), { name })` / `images.build(ImageBuilder.from_dockerfile(...), name=...)`, a direct wait on that image (`images.get(id, { wait: 'ready' })` / `images.get(id, wait="ready")`), then create from it; the run deletes the image it built, also when a step fails. |
| dynamic build | `dynamic-build` | ✅ Create sandboxes from inline Dockerfiles, read their build logs, and verify the files produced by each Dockerfile. Reports create durations without assuming a speedup. Requires image-build support. |
| dockerfile sandbox | `dockerfile-sandbox` | ✅ The happy path — one call builds an inline Dockerfile and waits for the sandbox to start (the example checks it did), then proves the baked script, `ENV`, `WORKDIR` and data file all survived into the sandbox, and round-trips a file at runtime. `DAYTONA_KEEP=1` leaves it running to poke at. Requires image-build support. |
| local files | `local-files` | ✅ `ImageBuilder` with local files: copies a project directory and a file into the image, builds it with its context, checks the files are there and that the directory's `.dockerignore` kept a log file out. Requires image-build support; TypeScript needs Node.js. |
| build logs | `build-logs` | ✅ Prints Dockerfile build output (`sandbox.build_logs()` / `buildLogs()`), including each `RUN` step's stdout and a failed build's reason. Also reads logs for a second sandbox created from the same Dockerfile. Requires image-build support. |
| pagination | `pagination` | ✅ `images.iter()` for lazy all-pages traversal plus manual `images.list(...)` cursor control. |
| `secrets` (+ env) | `secrets-env` | ✅ `secrets.set/iter/delete` (a run-scoped name) + attach via `secrets: [name]`, alongside per-sandbox `env`. Shows the key contrast — **env vars carry real values into the sandbox; secrets show only a placeholder there** (the real value is used only in outgoing requests to the allowed domains). |
| volumes | `volumes` | `volumes.get(name, { create: true })` / `volumes.get(name, create=True)` and mounts at different paths, including a subpath. See also `volumes_share.*`, which pulls a running sandbox's copy of the volume (`sandbox.volumes.pull()`). |
| computer use | `computer-use` | Opt-in: set `DAYTONA_DESKTOP_IMAGE` to a project image with a desktop, in a region where the platform offers desktop automation (elsewhere the calls raise `AddonUnavailableError`, 503 `ADDON_UNAVAILABLE`). Starts the desktop, waits for it, records a mouse move, typing and a screenshot, then checks the recording's `status` before downloading it (a `failed` recording has no usable file, and an `interrupted` one may be partial or unplayable, so the example downloads neither). |

Not covered here: network settings.

## Environment

| Var | Default | Notes |
|---|---|---|
| `DAYTONA_V2_API_URL` | `https://api.daytona.com` | Daytona API (a regional endpoint or a test environment) |
| `DAYTONA_API_KEY` | — (required) | `dtn_...` API key |
| `DAYTONA_DESKTOP_IMAGE` | — (opt-in) | project image name or `img_…` id with a desktop; runs `computer-use` |
| `DAYTONA_IMAGE` | `python:3.12-slim` | registry image the examples start from. A sandbox is created from a project image, so the examples that create one directly register it once as `examples-<image>-<digest>` and reuse that registration. The build and volume examples use the registry image itself as their base (`FROM` / `ImageBuilder.from_registry`) |


Mint a project API key from the dashboard (it needs sandbox read/write permissions).

## Running

```bash
cd examples

# Build/link deps once (uses the local SDK via file:../sdk-typescript).
npm install
(cd ../sdk-python && uv pip install -e . || pip install -e .)

# TypeScript
DAYTONA_API_KEY=dtn_... \
  npx tsx typescript/exec-command/index.ts     # or: npm run exec-command

# Python
DAYTONA_API_KEY=dtn_... \
  PYTHONPATH=python python python/exec_command.py
```

### Run them all

```bash
DAYTONA_API_KEY=dtn_... \
  ./run-examples.sh            # both languages
./run-examples.sh ts           # typescript only
./run-examples.sh py           # python only

# Include the opt-in volume examples:
DAYTONA_RUN_VOLUMES=1 DAYTONA_API_KEY=dtn_... ./run-examples.sh

# Include the process exit action example:
DAYTONA_RUN_PROCESS_EXIT=1 DAYTONA_API_KEY=dtn_... ./run-examples.sh
```


### Static validation (no API access needed)

`tsc --noEmit` and `mypy --strict` over every example, plus offline tests
(`typescript/examples.test.ts`, `python/test_examples.py`) that run the
exec-command, file-operations, git, lifecycle, ci-job, images, secrets-env, dynamic-build, local-files,
build-logs and volumes-share examples (and the Python dockerfile-sandbox)
against a fake client and check their exit codes and cleanup. CI runs the same
command (`Examples CI`). `check` uses `../sdk-python/.venv` when it exists, so
install the SDK's dev extras there:

```bash
(cd ../sdk-python && python3 -m venv .venv && .venv/bin/pip install -e ".[dev]")
./run-examples.sh check
```

## Shared-volume persistence

`volumes_share.py` and `volumes_share.ts` share one volume between sandboxes.
Each sandbox works on its own copy of a volume, and its writes are saved to the
volume in the background. A running sandbox picks up other sandboxes' changes
only when it calls `sandbox.volumes.pull()`, and a new sandbox may not see the
latest writes yet either, so the scripts check for the data they need and pull
until it is there:

1. Sandboxes A and B mount the volume. A writes a file; B pulls until it sees it.
2. B appends a line; A pulls until it sees it, so B's write is known to be
   saved. Then A and B are deleted.
3. Sandbox C mounts the volume and pulls until it sees both writers' data.

A writer's data is confirmed by another sandbox seeing it; the scripts do not
rely on deleting a sandbox to save its writes.

`EXAMPLE_SYNC_TIMEOUT_SECONDS` sets how long a reader keeps pulling (default 120) and
`EXAMPLE_POLL_SECONDS` sets the pause between pulls (default 3).
`DAYTONA_KEEP=1` retains the resources for inspection. Both scripts use
`https://api.daytona.com` by default.

```bash
cd examples
DAYTONA_API_KEY=dtn_... python volumes_share.py
DAYTONA_API_KEY=dtn_... npm run volumes-share
```
