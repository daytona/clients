# Daytona Python SDK — development

Contributor notes. Not shipped in the package (`pyproject.toml` `readme` points
at `README.md` only). The user-facing README must stay free of internal
details — see `../AGENTS.md`.

## Package layout

`src/daytona/` is the Python package. The root (`__init__.py` + `_client.py`)
exports the two root clients (`Daytona`, `AsyncDaytona`), their shared
`DaytonaConfig`, and the error hierarchy. Every operation goes through a
version namespace:

- **`src/daytona/v2/`** — the v2 SDK. The authored classes are async-native:
  every network-touching method is `async def` and the async names carry the
  `Async` prefix (`AsyncDaytona`, `AsyncSandbox`, `AsyncProcessHandle`,
  `AsyncWatchHandle`, …; the clients `Daytona` / `AsyncDaytona` are not exported
  from `daytona.v2`, the root builds them). The synchronous surface (`Daytona`, `Sandbox`,
  `ProcessHandle`, `WatchHandle`, …) lives in `src/daytona/v2/_sync/`, which is
  **generated from the async classes** by `gen/gen_sync.py`. Never edit files
  in `_sync/` except `_sync/_runtime.py` (the hand-written sync bridge).
  Change the async class, run `python gen/gen_sync.py`, commit both.
  `tests/test_sync_surface.py` fails on drift and proves every public async
  method has a bare-name twin with identical parameters.

- **`src/daytona/v0/`** — the publish-time v0 bundle, copied from a
  `daytona/clients` release tag by `scripts/bundle-v0.sh` and **never
  committed** (git-ignored; absent in a source checkout). The `hatch artifacts`
  setting in `pyproject.toml` includes it in wheel and sdist at publish time
  despite the gitignore.

## Volumes

`services.AsyncVolumesService` implements the platform `volumes` namespace:
list/iterate, get by name or ID (optionally create on a miss), create and
delete. `volume.py` re-exports it. `types.py` owns `Volume`, `VolumeMount`,
`VolumeState` and `VolumeType`. `_api_core.py` parses volume responses with
the generated contract models; unknown enum values remain available through
`raw_status` and `raw_type`.

`AsyncSandbox.volumes` lazily creates `AsyncSandboxVolumesService` against
the sandbox's transport and clears the cached service when that transport
changes. `sandbox_volumes.py` owns the shared pull request validation and
response parser. A pull wait up to 30 seconds is one request; a longer one
is spent in rounds of at most 30 seconds (`PULL_ROUND_SECONDS`) while the
result is `pending`. Errors are never retried; callers retain the request ID
and decide when to retry. Tests cover sync/async HTTP parity, wait budgets,
validation, pending replay, error metadata and unknown statuses.

`create()` and `create_macos()` serialize `volumes` mounts;
`create_from_build()` forwards the option to `create()`. macOS accepts only
read-write disk mounts and cannot combine them with `persistent=True`.
`gen/gen_sync.py` includes both volume services; regenerate `_sync/` after
changing their async APIs. Volume names are exported by `daytona.v2`, with
`VolumeMountV2` / `VolumeMountV0` distinguishing the shared type names.

## Bundling v0

`Daytona().v0` is the v0 Python SDK (from `daytona/clients`) bundled under
`daytona.v0`. The bundle is produced at publish time, not committed, and must
never be hand-edited. The tooling lives in `scripts/`.

**Bundle command:**

```bash
scripts/bundle-v0.sh [--lang python|typescript|all] [--src DIR] [TAG]
scripts/bundle-v0.sh --clean
```

- `TAG` defaults to the pinned 0.x tag in `scripts/v0-sdk-version` (line 1,
  today `v0.242.0`; line 2 is the commit the tag peels to, which the scripts
  verify), the single source of truth for releases. Bumping the v0
  namespace is a two-line PR to that file plus a 2.x release. Passing `TAG` or
  setting `DAYTONA_V0_TAG=<tag>` (shape `vX.Y.Z`) overrides it for testing only.
  `scripts/resolve-v0-tag.sh [--verify]` prints the effective tag and,
  with `--verify`, fails unless it exists in `daytona/clients` (an sdk-ci check).
- `--src DIR` uses an existing local checkout of `daytona/clients` at that tag
  instead of cloning one.
- `--clean` removes the bundle from `src/daytona/v0/` and empties the `v0-sdk`
  extra in `pyproject.toml`. Restore `sdk-typescript/package.json` and
  `sdk-typescript/package-lock.json` with `git` if needed.

**What the Python helper (`scripts/bundle_v0_python.py`) does:**

1. Copies `<sdk-python>/src/daytona/` to `sdk-python/src/daytona/v0/`.
2. Rewrites every absolute `daytona` import to `daytona.v0` and fails if any
   absolute import remains.
3. Replaces `importlib.metadata.version("daytona")` (which would otherwise
   return the 2.x distribution version) with a fixed function that returns the
   bundled release's own version string, so the v0 SDK's `X-Daytona-SDK-Version`
   header reports the bundled release.
4. Hides v0's client classes (`Daytona`, `AsyncDaytona`, `DaytonaConfig`)
   behind the private names the root's `.v0` reads (`_Daytona`, …); the public
   names raise an `ImportError` naming `Daytona().v0`.
5. Appends `…V0` aliases for the names `daytona.v2` exports too (e.g.,
   `SandboxV0`, `ImageV0`), and writes `_bundle.py` with provenance metadata.
6. Fills the `v0-sdk` extra in `pyproject.toml` with v0's runtime dependencies and
   its six generated API clients, each pinned to the bundled release's version.

**Guard:** `scripts/check-no-bundled-v0.sh` fails CI if the bundle or
its `pyproject.toml` fills were committed. It checks the git index (so
`.gitignore` cannot hide a force-added file). The Python `v0-sdk` extra must be
committed as `v0-sdk = []`; the bundle script fills it at publish time.

**Local smoke test:**

```bash
# 1. Bundle v0 into the Python package
scripts/bundle-v0.sh --lang python

# 2. Install into a scratch venv and verify the import works
cd sdk-python
uv venv /tmp/daytona-v0-smoke
uv pip install --python /tmp/daytona-v0-smoke/bin/python -e '.[v0-sdk]'
/tmp/daytona-v0-smoke/bin/python -c "
from daytona import Daytona, DaytonaConfig
assert callable(Daytona(DaytonaConfig(api_key='x')).v0.list)
print('ok')
"

# 3. Clean up (empties the v0-sdk extra and removes src/daytona/v0/)
../scripts/bundle-v0.sh --clean
```

## Design references

- Python ↔ TypeScript parity contract: [`../AGENTS.md`](../AGENTS.md).

## Implementation notes

### Delete completion

`AsyncSandbox.delete(timeout=60)` (and its generated sync twin) requests
deletion, then waits for `destroyed`. A 404 for the sandbox during that wait
(a plain read's) also means completion, as do an id a complete batched read
omits and the
events stream's not-found when the stream reports it knew the sandbox
(`was_known`) or the client has seen a snapshot or event under that spelling
of the id (`_known`, kept per spelling, as the subscribe frame's `known` flag
is; a not-found for a spelling it has not seen moves the wait to the batched
reads, which match answers by sandbox identity and so decide the same way);
a not-found from a learned endpoint's stream is no answer (socket keys,
`_SocketKey(value, learned)`, keep learned endpoints and region tags apart,
as in Go, so a region tag's stream serves only that region; decided by the
socket's key, never the region map: every sandbox of that region waited on
there moves to the region's own stream in one batch, `_retry_region`, whose
not-found then counts, so this happens once, and the old stream's later
frames for them decide nothing); the handle is updated to `destroyed` (raw state
`deleted`). A failed batched-read request is never one: its 404 is a 501
`NotSupportedError` (`_batch_route_missing`); a transient failure of it (no
response, a client timeout, a 429, a 5xx other than 501) is retried next
round (not the final check's one read, which is never retried); and any
other failure of it is marked (`mark_batch_request_failure`) and ends the
waits it read with its error, so `delete()` raises it
(`is_batch_request_failure`). Ordinary `refresh_data()` and other waits
still propagate 404. The
private waiter (`_wait_for_state`) treats `destroying` as progress when
targeting `destroyed`. `stop()` similarly waits for `stopped`; it clears
`start_pending` and `start_timeout_at` at acceptance and again once its wait
ends, the second time only when the handle accepted no wake meanwhile
(`_wakes`, counted by `_adopt_wake`). When the stop's answer carries its
version (`_stop_version`), the order against it decides instead: a wake
accepted at a lower version is cancelled, and a delayed answer to it is not
adopted; one at a higher version is never cleared, either time. So is a
pending start an observation showed at a higher version (`_pending_version`,
recorded by `_keep_wake_fields`: another caller's wake a refresh read during
the stop); only an observation that itself says `start_pending: true` records
it, not one that omits the field and leaves the handle's. Without that version, the count decides. A wake
answered without a version (none, or 0) fences nothing and records no
`_wake_version`, but when it carries `start_pending` the handle still takes
it, the deadline and a cleared `last_error`, and `_wakes` counts it; one that
carries neither changes nothing. Nor does one whose request went out before a
stop the handle sent: nothing orders the two answers, and the stop cancelled
it. The handle numbers its lifecycle requests in send order (`_submitted`:
one number when the request is built, the next at each attempt the transport
sends, through `RequestSpec.on_send`), and `_stop_submitted` is the latest
accepted stop's, set once its answer arrives: a refused stop cancels nothing. A delayed answer to a wake older than one the
handle already adopted is not adopted either, so `_wake_version` only rises
and the newer wake's fields stand; nor is one at a version below the
highest one the handle observed (`_seen_version`, which a lagging read never
lowers: a read or frame showed the sandbox past it,
its start perhaps already ended), though that wake's wait is still fenced
at its version. A frame or read older than the latest wake or
stop the handle accepted (the higher of `_wake_version` and `_stop_version`)
never overwrites its wake fields (`_keep_wake_fields`, after `_adopt_read`,
`_adopt_batch_item` and the wait's frames), whether or not the wait taking it
is fenced: the newer wake's fields, or the stop's clear, stand. Nor does one
older than the highest version the handle already took (`_seen_version`):
a delayed read does not bring back a start a newer observation showed
ended; the wait's own verdict still judges the observation itself. Nor does one
without a version while either is known: it cannot be ordered against them.
When the wake's or stop's answer omits its version (or sends 0), the handle
has no version to order by, and observations without one still replace the
fields.

All lifecycle methods take `timeout=` in seconds (default 60, `0` unbounded).
The v2 client's methods delegate to the handle, including when given an id.
Timeout raises `RequestTimeoutError` (source `SDK`); a terminal state raises
`SandboxTerminalStateError`. Server errors decide class and persistence
support, without client-side lifecycle prechecks.

An observed `destroyed` state does not guarantee that deleting the sandbox's
image or snapshot will succeed without a conflict. Callers must still handle
`ConflictError` (409) from those operations.

### Create, fork and public metadata

All create sources use `_create_with_wait`: a terminal response is checked
before any early return, including `wait_seconds=0`. A terminal wait outcome
or a sandbox no longer found during the wait also raises
`SandboxTerminalStateError`, with `operation="create"` and `sandbox_id` for
recovery. A not-found has public state `destroyed` without an invented wire
status, keeping only a known sandbox error as its reason; a failed batch
request is not a missing sandbox. A spent budget or
another SDK read error still returns the accepted handle.
Fork alone uses `_wait_without_raising_for_its_end`: it returns the handle
for every SDK wait error, including a terminal state or a missing sandbox.
Non-SDK errors and cancellation propagate in both cases; a cancelled create
may already have created a sandbox. The request itself can fail, including
`SandboxCreateRequestTimeoutError` and `SandboxCreateConnectionError`, which
carry the idempotency key because a sandbox may exist. A named create retains
its failed sandbox until deletion releases the key. The fork's detail read counts
against `wait_seconds`; if it fails, the handle is built from the fork
response (id, status, `forked_from`, class) and no wait follows.

A create first checks for terminal failure, then returns with no wait and no read when its response already reports
the sandbox started, when `wait_seconds=0`, or when the server's hold and any
retry time used up a finite budget; otherwise it waits with the
rules below. A fork's handle keeps its detail read, made before its wait.

Reads in `_wait_for_state`:

- A wait decided by a target event makes no further request, except
  a macOS sandbox coming up that reaches `started` (the last bullet)
  (`_on_observed` takes the frame's state and error message verbatim, so
  a frame without one clears the handle's; its `start_pending` and
  `last_error` apply each only when the frame sent it, an explicit null
  `last_error` clearing the handle's (`WaitOutcome.last_error_sent`, kept
  with the held frame), and a `started` frame leaves no pending start, all
  subject to the version guard (`_keep_wake_fields`: a frame older than the
  latest accepted wake or stop, or than the highest version the handle took,
  leaves its wake fields as they were, even when the frame decides the wait); only `_observe_destroyed`, for a
  404 during a delete, keeps a message held with `destroyed` through
  `_kept_error`; `spot_evicted_at`, the lifecycle-policy deadlines and the
  activity clock stay as of the last read).
- The rules themselves are in the README's "How waits work"; this is where
  they live. While the socket works, the sandbox is read over HTTP only to
  confirm a terminal report, for the final check's one batched read, and for
  the read after a macOS sandbox coming up reaches `started` (`WaitHub`,
  contract `client_rules`). A terminal report
  that is not a target (any of the wait's terminal states: `error`,
  `destroyed`, and `destroying` unless the wait targets `destroyed`, as a
  delete does, plus an operation's own failure states, such as `started`
  for a pause, `stopped` for a resume, or `stopped` / `paused` for a
  restart's last step), whether a frame brings it or
  the hub held it when the waiter registered (the handle takes either first,
  `_observe`, so a read that then fails leaves the report on it), goes to
  `_report_terminal`:
  one read per report and socket (`_confirm_reads` / `_confirm_read`,
  shared by every waiter on the id, judged per waiter by `_judge`) decides;
  reads that fall due within `_CONFIRM_WINDOW_S` (20 ms) for ids of one
  socket and transport go out as one unheld batch-wait (`_confirm_fetch`,
  `_flush_confirm_window`, `_confirm_batch`, through `_batch_request`), one
  id per sandbox whatever the spellings of its waits, split into requests of
  at most `_BATCH_MAX_IDS` (200) sandboxes and `_BATCH_MAX_ID_BYTES` (11,000)
  URL-encoded id bytes, each id charged 3 more for the `%2C` separator, which
  keeps the query under the API's 12,288-byte limit; a lone sandbox stays a
  plain `GET /sandboxes/{id}`, and so does a sandbox a fenced wake waits on
  once a batch-wait read of its report could not decide it (or one of its
  waits reads plainly, `plain_reads`). A
  request is bounded when
  the window flushes by the latest budget among the waits on its ids then
  (`_confirm_bound`); one cut short by that bound while a wait that joined
  after it went out still waits is no read for that wait (`_CutShort`), and
  the report is read again. A fenced wait takes a batch-wait item of its
  report, in flight or stored, only when the item carries its wake fields
  (`_carries_wake`: `start_pending` a boolean, at a version above 0); never an
  item without them, a failed request or one that omits the sandbox
  (`_fenced_unread`; the request kind decides, `_Confirm.batched`, and a
  failed plain read decides as before): it stays unjudged and the report is
  read again at once (`_confirm_read`'s `retry`, or `_read_for_fenced` for
  a stored read), which the flush then sends as a plain read.
  A read that shows the waiter's target resolves it, and one that shows a
  terminal state no lag can show (or the reported state again) raises with
  the read's state and reason; so, for a fenced wake, does a read at or
  above the report's version that settles the wake (a resting sandbox
  whose start is no longer pending), before the lag check, whichever
  resting state it shows (`_lag_free`). A read at the report's version and
  status that omits the start's fields keeps the report's
  (`_with_report_wake`, which marks the outcome `wake_from_report`), and the
  wait's handle takes those merged fields too, so a confirmed
  `QueueTimeoutError` leaves `last_error` set; a report that sent
  `last_error: null` clears the handle's, and one that omitted it keeps the
  handle's (`last_error_sent`, carried through the merge); any other read (a state the wait goes on
  through, or a terminal state a lagging read can still show) refutes the
  report: its
  `(wire status, version)` goes into `refuted`, frames and held states
  repeating it decide nothing (`repeated_at` makes the final check still
  read), and while it repeats it is read again on the back-off of
  `_CONFIRM_REREAD_S` (2 s, 4 s, 8 s, 16 s) then every `_CONFIRM_REREAD_MAX_S`
  (30 s), counted from when
  the last read's answer arrived (`_Confirm.answered_at`, one instant for
  every sandbox the request read, so they fall due together however long
  their waits take to resume; re-reads a late wait restarts after they
  stopped count from the later of that answer and the restart) (each lengthened
  by 0-20%, never shortened, drawn once per collection window), until the
  stream applies a frame (under the contract's `version_rule`) at least as
  new as the report with another wire status, or the same status at a
  higher version (`_dispatch_state` → `_drop_confirm`:
  either is a new report, and a terminal one starts its own confirmation),
  a read decides or the last
  wait the report is a target or terminal state of leaves
  (`_concerns_a_wait`, checked before each re-read); a later wait that joins
  on a repeat of the report and that it would end or fail restarts them
  (`_judge_refuted_repeat`), and a later wait for which a stored read
  refutes the report marks it refuted and starts them (`_report_terminal`). A refusal of the read's own client (401, 403, closed)
  fails only the waits reading through that client (`_reader_of`); the
  others read again through theirs. A waiter whose budget runs out while its report is being read raises
  the report (`pending_report`); an ordinary failed read raises it too, for
  the waits it is a terminal state of (`_apply_failure`: a wait whose target
  is the reported state, which joined a repeat of a refuted report, is not
  decided by it and goes on to its own deadline).
  These raise their own error instead: refused credentials
  (`AuthenticationError`, `ForbiddenError`) and a closed client
  (`ClientClosedError`), for the waits reading through that client; a
  response that breaks the contract (`BadRequestError` of source `SDK`,
  `_breaks_contract`); a not-found (`NotFoundError`; after a reported
  `destroyed` it confirms the report instead); and an unexpected error that
  is not a `DaytonaError`, as it is. The caller's cancellation
  propagates as `asyncio.CancelledError` (`wait`), and the shared read goes
  on for the other waits. With
  `confirm_held` (start, restart), a held target is confirmed by re-subscribing the
  id: a held target, or a snapshot answering a subscribe sent before
  `confirm_since`, confirms nothing; a snapshot answering a subscribe sent
  since then decides, and so does a live event, which is a new transition
  (`sent_at` keeps each id's unanswered subscribe times, paired oldest
  first: `_answered_subscribe`; a per-id `LIMIT` drops the newest,
  `_refused_subscribe`). Otherwise a target decides at once. The final check, for a
  bounded wait the event stream decides (`_final_check` returns while the
  socket reads in batches: a wait read in batches has none), re-subscribes at min(15 s, budget / 4) left (±10%) and joins one batched
  read only when the id's own answer to it (a snapshot or a per-id
  NOT_FOUND: `answered_at`) does not arrive within min(the pong deadline,
  half the budget left) of the re-subscribe going out, or when the
  re-subscribe has not gone out within that window of being queued while
  the socket has no open connection (`_subscribe_sent`'s `send_by` and
  `sock.ws is None`: a dropped socket whose reconnect hangs; checked at
  `send_by` and again when `_signal_subscribes` reports a closed connection
  or a move; on an open connection it waits for the send, the client's own
  pacing; a window shorter than the flush delay brings the flush forward
  to now, never sooner than one flush delay after the last flush,
  `_enqueue_subscribe_ids(within=…)` with `last_flush_at`, set when the
  flush wakes and takes its pending ids, so each socket starts at most one
  flush per 50 ms; that bounds flush starts, not frames: a flush sends its
  unsubscribe frames, then its subscribe frames, under `flush_send_lock`
  (the unsubscribes free the server's per-socket capacity first),
  and one that waited there for the subscribe budget sends right after the
  one before it; the sweep and the refused-id retries send
  their own frames, once a second and one batch per 2 s),
  or at once when the id is refused with `LIMIT` meanwhile (`final_check_schedule`,
  `_subscribe_sent`, `limited_at`, `_final_check_refused`), on the socket
  that holds the id then; other ids' frames and pongs do not count, and
  neither does a snapshot that repeats a refuted report (`repeated_at` at or
  after the re-subscribe): the one read still runs.
- When no socket can decide (events off, a mint refused with 404 or with 501
  `WORKLOAD_PLANE_ELSEWHERE` (any other 501 is a failed connect), three failed connects in a
  row (`consecutive_failures`, reset by the replacement socket's first frame,
  not when it opens, and once the fallback window has passed; the
  refused-mint back-off, `mint_refusals`, resets only when a socket opens,
  `_connect_and_run`, whether or not it then sends a frame), any pause
  before the next connect longer than the batch minimum interval
  (`_pause_before_connect`: a retry hint, the reconnect back-off), and from
  a reconnect until the new socket's first frame), the hub reads its waiters
  in batches (`_run_batch`, `GET /sandboxes/batch-wait`, slots keyed by reader
  transport, socket endpoint and read query, each slot holding at most
  `_BATCH_MAX_IDS` (200) sandboxes and `_BATCH_MAX_ID_BYTES` (11,000)
  URL-encoded id bytes, each id charged 3 more for the `%2C` separator, under
  the API's 12,288-byte query limit, a sandbox charged once whatever the
  number of its waits: `_slot_cost`). A fenced wake (`wake_version`) is
  read unheld, in the same batches as other unheld waits, and decided by
  its item's wake fields; an item without them (`_carries_wake`: an older
  server omits `start_pending`, version 0 marks an overlay mismatch), an
  answer that omits its sandbox (under `X-Daytona-Cells-Failed` or not) or a
  batch request that failed with a `DaytonaError` (an HTTP or SDK failure,
  transient or not, a 501 included; any other exception still fails every
  waiter of the batch at once) moves it
  to a slot of its own (`_read_plainly`: `plain_reads`, the key's last member, found through
  `_plain_slots`), read at once and from then on with an unheld
  `GET /sandboxes/{id}` on the same pacing, events off included; that
  answer is a full read (`full_read`), which the handle takes whole. Events off
  and a mint refused with 404 or 501 `WORKLOAD_PLANE_ELSEWHERE`
  (`permanent_fallback`) read for as long as the waits last, since no socket
  comes; the other cases read until a socket decides again. A socket that
  refuses the credential three times in a row (`_MAX_CREDENTIAL_REFUSALS`:
  three closes with `4401` in a row, `credential_refusals`; the socket's
  first frame, or a close or failed connect of another kind, resets the
  count; a refused mint, `_MintRefused`, leaves it as it is; the first two
  refusals are retried after the reconnect back-off, which stays under the
  batch minimum interval, so no batched reads run meanwhile; since a refusal
  does not reset the count, a wait that starts later tries the stream again,
  and a `4401` on that connect, with no frame and no close or failed
  connect of another kind in between, ends it)
  is the exception: its waits end with `AuthenticationError` (401
  `UNAUTHORIZED`, source `SDK`, `_fail_socket_waiters`, which also drops the
  socket's confirmations and per-id answer state, as TypeScript does) and
  are not read in batches; a ticket mint refused with 401 or 403 ends them
  with that error the same way (`_AuthError`). Go reads such waits in
  batches instead, where the API's own 401 or 403 ends them: after the
  third `4401` it tries the stream again 60-72 s later for waits that start
  after that (a `4401` on that connect, with no frame and no close or
  failed connect of another kind in between, moves them to the batched
  reads), and after a refused mint it never does. A batched read evaluates the
  state at once, with no confirming read (a target returns, a terminal state
  raises, any other state is read again next round), and the handle takes
  the item's state; every other field the item carries with a non-null value
  replaces the handle's, while an omitted or null one keeps it
  (`_adopt_batch_item`, `_BATCH_ITEM_FIELDS`), except that a `started` item
  clears `start_pending` and `start_timeout_at` whatever it carries or omits
  (a running sandbox has no pending start; a full read or list item says
  `start_pending: false` then too); the error message, `last_error` and
  `start_timeout_at` follow presence instead: an omitted one keeps the
  handle's, and an explicit null clears it (the API always sends `error`,
  null when no failure is recorded), still under the older-than-wake guard
  (`_keep_wake_fields`). An item (or read) that says `start_pending: false`,
  or is `started`, clears `start_timeout_at` whatever deadline it carries:
  no start waits. Rounds are spaced by
  the interval lengthened by 0-20% (`_batch_spread`), never shortened; an
  answer that arrives once the next round was due (a held read, its first
  renewal included) also delays that round by the lengthening, counted from
  the answer (`quiet_until`). An id
  too long for any request, or a well-formed id of another kind, is refused
  by every wait and lifecycle call before any request
  (`refuse_unreadable_id`). An id omitted under `X-Daytona-Cells-Failed`, or
  next to an item that names no id (skipped), is read again in the next
  ordinary round, its unread read kept as the timeout's cause (the
  event-stream final check's one read is not retried: it stops there and the wait runs out); a
  transient
  batch failure is retried next round (again not for the final check), and
  any other fails the round's waiters, marked
  (`mark_batch_request_failure`) so a 404 there is never a missing sandbox.
  None of these applies to a fenced wake: it moves to plain reads instead
  (above), whose answer decides, a 404 there included.
- The macOS post-target read: `start()`, `resume()` and the create and fork waits
  (`_wait_without_raising_for_its_end`) pass
  `read_after_target=self._is_macos`, checked when the report arrives, for
  the boot mode and the reservation. It happens while budget remains and
  only for `started` (not for a fork that ends `paused` or `stopped`, nor
  `destroyed`), and not when a plain read (`full_read`) resolved the wait,
  since it already carries them. A failed read is suppressed and the observed
  success stands, unless the client was closed or the call cancelled; a successful one decides (a target returns, `destroyed` /
  `error` raise, `destroying` raises unless the wait targets `destroyed`, any
  other state polls on under the same deadline).

An operation's own failure state (`started` for a pause, `stopped` for a
resume, `stopped` / `paused` for the last step of a restart) is also the
state before it, which a lagging report shows; the confirming read decides
it. With batched reads, the server holds a loose `wait=paused` on `started`,
and `wait=running` on `paused`, for the whole slice, so such a failure is
reported up to one 30-second slice later; a loose `wait=running` answers
`stopped` at once, so a lagging `stopped` row can still fail a resume or a
restart's last step (an accepted residual risk). With the version fence,
a restart's first step also ends on `started`, but only on one at a known
version at or above the fence (`_TargetPredicate.versioned_states`): a
`started` without a version may be the one before the restart, and the wait
keeps going. `start()` has no such
state: it sends its one request and waits for `started` with the default
terminal states, so a sandbox that stays `stopped` or `paused` runs the
budget out. Create uses whole-second `wait_seconds`;
fork permits fractions and uses `0` to skip waiting. Forks refresh the source
before submission when waiting (`_fork_wait_targets`, as TypeScript's
`forkWaitStates` and Go's `forkWaitTargets`), and the source's read state
picks the target:

- `started`, `queued`, `creating` or `starting`: `started`;
- `paused` or `pausing`: `paused` for a Linux source keeping memory (the
  default), else `stopped` (a macOS source, or `memory=False`);
- `stopped` or `stopping`: `stopped`;
- `unknown`, `error`, `destroying` or `destroyed`: the first of `started`,
  `paused` and `stopped`.

`start()` immediately sends `POST /sandboxes/{id}/start`, regardless of
cached state: no initial read, settling, running no-op, or joining another start.
Submission is outside the terminal-error enrichment catch, so API errors
propagate unchanged, without fallback or translation. An accepted start waits
for `started` with the full timeout budget from acceptance, less time spent on
refused attempts and retry pauses, independently
of the request timeout. It uses the default terminal states because early reads
can still show its original stopped or paused state.
It enables `confirm_held`, as restart's steps do: a target the hub already held
(it may predate the request) is confirmed by re-subscribing the id, and only
the snapshot answering that subscribe, or a live event, decides; a stopped or
paused answer leaves the wait going. A fresh target event still needs no read
except for the macOS post-target metadata read.
A paused sandbox cold-boots from disk and discards saved memory and running
processes; start never substitutes `resume`. `resume()` remains the paused-only
operation that preserves both memory and running processes, sending its own
`/resume` request.
The client methods delegate to these handle methods, including by-id calls.

`_capacity_retry.send_with_capacity_retry` retries create, start and resume
only after explicit HTTP 503 (any code) or HTTP 429 other than `LIMIT_EXCEEDED`.
It reuses `_read_retry.retry_after_hint_seconds`; an absent hint uses
1-second backoff doubling to 10 seconds, and an explicit zero retries at once.
The call's wait budget admits
attempts, never cancels an admitted POST, and readiness loses only elapsed time
from the first attempt's start to the accepted attempt's start. With no refusal,
readiness keeps its existing budget. Create's zero wait admits no retry;
lifecycle's zero timeout leaves retries and readiness unbounded, as do values
above the timer maximum. The
close-aware transport pause propagates closure and cancellation.
Creates retain their capped wire hold, one body and idempotency key across
attempts, and the original long-poll request timeout. Their readiness budget
also subtracts the response's `wait_cap_seconds`. Build submission is not retried.

`create_from_build()` submits the build as an ordinary request (bounded by
`request_timeout`), then always waits for the image with its independent
`build_timeout` budget (`None` or `0` is unbounded), starting after the
submission, then creates with the caller's full `wait_seconds`. An image in
`failed` or `error` is a failed build. Build failure raises `ImageBuildFailedError`
with `image_id` and `build_error`; build timeout raises `ImageBuildTimeoutError`
(a `RequestTimeoutError`) with `image_id`.

All create sizing lives in `resources` (`Resources` / `MacosResources`).
Use integer `memory_mib`, `memory_max_mib`, `disk_mib`, `disk_max_mib`
(macOS has no `*_max_mib` fields). `_resource_mib` checks the 1..2147483647
int32 range and unit agreement before a create or build request. macOS
minimums are 4096 MiB memory and 81920 MiB disk: smaller values are refused,
not raised to a floor, and the same int32 upper bound applies. Desktop
resource floors are enforced by the API (a server `BadRequestError`): GNOME
needs at least 2 cores and 8192 MiB, XFCE at least 1 core and 2048 MiB.
Resource metadata and handle JSON report
the exact integer MiB sizes, including after refreshes and batch merges.
Public models are frozen keyword-only
dataclasses with tuples and timezone-aware datetimes, mapped from the
generated wire models in `_api_core.py`. The handle's metadata is read-only
properties over an immutable `_SandboxInfo` snapshot that `_update(...)`
replaces; `gen_sync.py` emits direct getters for the names in
`_SYNC_DIRECT_PROPERTIES`. Constructors of the exported handle and service
classes take `_`-prefixed parameters and are internal; the model dataclasses
stay constructible (keyword-only). `to_json()` returns a
`SandboxHandleJSON` with known metadata but no URLs or credentials; callers
reconnect with `get(json["sandboxId"])`.

Long polls (sandbox waits, image pulls, `images.get` / `snapshots.get` with
a budget) are governed by the wait budget, not `request_timeout`: each server
hold is the smaller of its slice (60 s for artifacts) and the remaining
budget, in whole milliseconds, and each read is capped at the smaller of the
hold plus a few seconds of slack and the time left before the wait's
deadline, so no read runs past it. That holds for sandbox waits
(`_refresh_data_within(deadline=...)`, as TypeScript's `refreshDataWithin`),
image pulls and artifact gets alike; a read the deadline cut is the wait
running out (`RequestTimeoutError`, source `SDK`). Artifact gets repeat holds
until the artifact settles, and raise that error when the budget runs out
first, never returning an unsettled observation; a budget above the timer
maximum repeats them without a deadline (`services._get_artifact`).
`ListResult` / `SearchResult` copy
`items` into a tuple in their constructors. The toolbox transport holds no
API credential: a handle sends its sandbox token only. A failed mint fails
the toolbox call when the handle holds no still-valid token (the next call
mints again); a failed proactive refresh keeps using an unexpired one. A 401
whose re-mint fails surfaces the 401, except a mint answered 403, which
surfaces the 403. A mint answered with 405/501 only stops the handle from
minting ports-scoped preview tokens. A toolbox URL from the API
(`toolbox_proxy_url`, never a caller's `toolbox_url`) must pass
`_core.api_supplied_url_allowed` (checked as given: no ASCII control
character, no backslash, no surrounding space, a host; then `https`, or `http`
to `localhost`, `127.0.0.1`, `::1` as written, case aside, and the host httpx
connects to, or under an `http` API URL); otherwise
`_check_api_toolbox_url` sets `AsyncTransport.refuse_base_url`, which every
request raises in `_request_token`, before a credential is resolved, and which
the pre-signed and MCP URL builders check (`check_base_url`). Build-context
part URLs are held to the same rule before any part is sent.

`list()` / `iter()` accept only `cursor` and `limit`. `search()` carries the
filters, including public `states`, which map to the API's status vocabulary
at the boundary. Named creates permanently support get-or-create; the
name-key helpers are internal. `find_by_name()` returns all matches and is
the explicit exception to the one-page list rule.

### Other implementation notes

- Interpreter runs code through
  `POST /processes {kind:"code", code, language, sessionId?}`.
  The caller's `timeout` (seconds) is client-side only. Context-free runs omit
  `sessionId` and share per-language interpreter state, whose `env` is fixed on
  first use. Isolated runs create their throwaway context with the private
  `_create_context(..., request_timeout=)`, which spends the run's budget.
- The async process, session, PTY, interpreter, filesystem, watch, git and
  computer-use classes take `_`-prefixed constructor parameters
  (`AsyncProcessService(_sandbox_id, _transport, ...)`): construction is
  internal, and tests build them positionally. (The generated sync wrappers'
  `(impl, bridge)` parameters come from `gen/gen_sync.py`.)
- With the sync client, SDK callbacks (a watch's `on_event`, `on_overflow`,
  `on_exit`) run on the bridge's event-loop thread, where `SyncBridge.call()`
  refuses to block. A class lists the coroutine methods that must still work
  there in `_SYNC_LOOP_VARIANTS` (`AsyncWatchHandle`: `stop` →
  `_stop_nowait`, `wait_for_exit` → `_exit_error_now`); the generator makes
  their sync twins call the non-blocking variant when
  `SyncBridge.on_loop_thread()` is true. `call_sync()` (property reads) runs
  directly on that thread; another watch's `stop()` / `wait_for_exit()`
  there raises `BridgeError`. Whether a call is a watch's own callback's is
  decided by the per-delivery token in `_WATCH_DELIVERY` (a `ContextVar`, so
  tasks the callback starts inherit it), never by the current task.
- A watch delivers nothing before `watch_dir()` has handed out its handle
  (`AsyncWatchHandle._published`). The async `watch_dir()` releases it as its
  last step, unless it runs on a sync client's bridge loop
  (`_bridge.on_a_bridge_loop()`); there the sync twin, listed in the async
  class's `_SYNC_AFTER_WRAP` (`AsyncFileSystemService`: `watch_dir` →
  `_publish`), posts the release to the loop with `SyncBridge.post()` once it
  has built its `WatchHandle`. Events read before `start` are held until
  `start` arrives, at most `WATCH_MAX_EVENTS_BEFORE_START` (4096). The caller holds the handle first only after a direct
  `await watch_dir(...)`: wrapped in another task (`gather`, `create_task`,
  `wait_for` on 3.10–3.11), or on the sync client, the first events can win,
  which is why the docs lead with signalling the handle's holder.
- Generated models decode through `_expect_model_from_dict`, in two steps.
  First `_check_container_fields` (an explicit stack, no recursion) reads the
  model's field types and checks shapes on the raw payload, nested
  models included: a list field holds a list, a map field an object, a
  nested-model field an object (oneOf wrappers, which may hold a string, are
  skipped), each refused by name, so the generated `from_dict` never iterates
  a `{}` or `""` as an empty list or a number as a raw `TypeError`. It also
  refuses, in every int- or float-typed field (in lists and maps too), a
  number `finite_number` rejects: an `int` beyond the float range or a float
  that decoded to infinity, which TypeScript's `JSON.parse` reads as
  `Infinity` ("must be an integer" / "must be a number", TypeScript's
  wording). Hand-written decoders of response numbers (the watch `fs`
  event) use `finite_number` directly. Then the
  model's own pydantic validation checks the values (types, required fields,
  enums), and its `ValidationError` becomes the malformed-response
  `BadRequestError` too. Contract rules pydantic does not know (non-empty ids,
  RFC 3339 timestamps, ranges) are the `parse_*` mappers' job.
- SSE: `SseParser.feed_message()` yields the raw `data:` text; a consumer
  parses only the events it knows, with `sse_json()` (the malformed-response
  error for non-JSON data). Handles reconnect through their namespace
  (`process.connect`, `process.connect_session`, `interpreter.connect_context`).
- Pre-signed file URLs are minted server-side: the SDK POSTs
  `{method, path, expires_at}` to `/sandboxes/{id}/files/sign`
  and composes the link from its own toolbox
  base plus the returned `signature` / `expires_at`; the signing key never reaches
  the client. `expires_in_seconds` is validated to 1 to 604800 inclusive
  (`SIGNED_FILE_MAX_TTL_SECONDS`) before the request. A direct `toolbox_url`
  override is rejected because pre-signed URLs require the sandbox's public
  endpoint. The raw decoded sign body goes through
  `filesystem._signed_file_url_from_payload` unshaped, so a JSON `null`, a
  list or a malformed object all raise a `BadRequestError` (400,
  `BAD_REQUEST`, source `SDK`) naming the field, with the same message as TS;
  so does a malformed sandbox access-token mint response. `sandbox.rotate_signing_key()` POSTs
  `/sandboxes/{id}/signing-key/rotate` with no body and returns `None` after
  the API's empty 204 response. The key is never returned; every outstanding
  link for the sandbox becomes invalid. Like minting, it is refused
  locally on a direct `toolbox_url` handle.
- Typed errors: status-level base classes plus code-specific subclasses;
  the code tables (`v2/_codes.py`, public read-only view `daytona.v2.codes`)
  are drift-tested against the committed catalogs under `../contract/`.
  Constructors are `XError(message, *, status_code=None, code=None,
  source=None, ...)`. Errors the SDK raises itself carry `source="SDK"`, and
  the catalog's status and code where it has one (`create_error(message,
  status, code, "SDK")` dispatches a `(source, code)` pair); client timeouts
  default to 408 `REQUEST_TIMEOUT`, connection failures carry the source only.
  One deadline covers the whole call (the bearer, the request, a 401 refresh
  and its retry): `AsyncTransport.send` / `request` / `open_stream` hold it.
- Request timeout: `request_timeout` (default 60 s, `0` = none) bounds the
  total time of one ordinary request (`_transport._request_deadline`, an
  `anyio.fail_after` around the httpx call, whose own timeouts are per phase).
  A spec with its own budget sets `timeout`, which replaces the request
  timeout with the same total-time meaning (`_transport._total_seconds`;
  `0` or above the timer maximum = none), or `unbounded_read` for a hold
  with no budget; file
  transfers set `RequestSpec(transfer=True)` or call
  `transport.request(..., transfer=True)`: no total deadline, whatever
  timeout they carry, but httpx's per-phase timeout of the request timeout
  (`_client_timeout`) bounds each idle phase, so a stalled transfer fails
  with `ClientTimeoutError`; with `request_timeout=0` it has no bound at all
  and runs until done or cancelled. Every buffered response body goes through
  `_body_limit` (`send_buffered` / `read_body`): `max_response_bytes`
  (client, or `RequestSpec.max_response_bytes` / `request(...,
  max_response_bytes=)` per call) is checked against the declared
  `Content-Length` before reading and against the bytes read, and the
  response is closed when refused. It reads the wire bytes (`aiter_raw`) and
  decodes gzip (also sent as `x-gzip`) / deflate itself, at most
  `DECODE_STEP` (64 KiB) per step: the
  kept body never exceeds the cap, and at most one step beyond it is ever
  produced in memory. Compressed data that stops before its end is a
  `ConnectionError`, as a body cut short on the wire is; gzip members that
  follow one another are all decoded, and other bytes after the last member
  are ignored. A deflate body's format (zlib-wrapped or raw) is decided from
  its first two bytes, however the network splits them. The clients send
  `Accept-Encoding: gzip, deflate` only, and any other `Content-Encoding`
  than `gzip`, `x-gzip` or `deflate` is refused undecoded; streams (`open_stream`, `open_exclusive_stream`) are
  bounded only until their response headers arrive, by the spec's own
  `timeout` when it has one, else the request timeout
  (`_transport._stream_open_seconds`; `0` or above the timer maximum =
  none). The transport bounds no stream's body as a total, but
  `open_exclusive_stream` keeps an explicit finite per-call `timeout` as
  httpx's idle-read bound on the body unless the spec sets `unbounded_read`;
  with no per-call `timeout` it clears the read bound, so the request timeout
  bounds no gap after the headers (a real-socket test in
  `test_client_config.py` pins each case). `build_logs._discover` and
  `read_build_logs` bound their body read themselves (`anyio.move_on_after`
  with a deadline from their timeout). The deadline starts before the bearer is resolved; the project-token
  exchange request is also bounded by the client's request timeout. The TypeScript transport
  implements the same rule.
- Build logs use URL-only discovery (`{"url": "https://…/build-logs/…"}`).
  `build_logs()` reads the discovered endpoint with `follow=false&format=text`;
  `follow_build_logs()` uses `follow=true&format=sse` and the processed cursor.
  State events carry status, optional error and deadline; availability is a
  separate `unavailable` event. Validate the destination before attaching the
  project key (`https` only, plain `http` for `localhost`, `127.0.0.1` and
  `[::1]`) and refuse redirects. Both modes preserve bounded reads and deadlines.
  Match discovered resources by UUID identity, including sandbox base58 IDs and
  region tags, because discovery canonicalizes the caller's ID spelling.
- Reserved sandbox `env` names: platform-reserved prefixes plus every
  `DAYTONA_*` name other than `DAYTONA_API_URL`, `DAYTONA_OTEL_ENDPOINT` and
  `DAYTONA_DOCKER_START` (`DAYTONA_SANDBOX_TOKEN` included). The API rejects
  the create with `400` naming the key.

## Local verification

```bash
uv sync --locked --extra dev && .venv/bin/python -m pytest -x -q
```

The suite also runs from the sdist, which unpacks as `daytona-<version>/`
with this project's `src/`, `tests/`, `pyproject.toml` and the two `gen/`
scripts the tests import at its root, and no `sdk-python/` directory or
anything else from the repository. A test that reads a file outside
`sdk-python/` (a contract under `contract/`, the TypeScript SDK, `scripts/`,
`upgrade/`) gets its path from `_repo_file("contract/…")` or
`_repo_scripts()` in `tests/_repo.py`: in a checkout they return the path (a
missing file still fails), outside one they skip that test, naming the file.
Never build such a path from `Path(__file__).parents[…]` directly.

Public type completeness (`pyright --verifytypes daytona --ignoreexternal`,
the "Python public type completeness" job in sdk-ci) is held to
`type-completeness.json`, which lists the symbols with a completeness gap
(none today) and the score:

```bash
uv sync --locked --extra dev --group typecheck
PATH="$PWD/.venv/bin:$PATH" python ../scripts/python_type_completeness.py           # check
PATH="$PWD/.venv/bin:$PATH" python ../scripts/python_type_completeness.py --update  # after fixing gaps
```

A new gap fails the job: annotate the public symbol (an attribute set in
`__init__` needs an annotation when it is a public name). A fixed gap the
baseline still lists fails too, so the list only shrinks; a pyright update
in `uv.lock` needs `--update` in the same pull request.

## Streaming response ownership

Build-log discovery, follow and one-shot reads go through
`AsyncTransport.open_exclusive_stream`, which gives each response a fresh
HTTPX `AsyncClient` of its own on an SDK-owned transport. Scoped transports
inherit the factory, not an active stream client. Other streams (process-log
iteration, filesystem watches) and ordinary API requests keep using the
root's shared client.

Cancellation needs no socket shutdown on the async path: the reader is a
suspended coroutine, so cancelling it (task cancel, a cancel scope, the
caller's `timeout`) releases the response from its `finally`, shielded, and
closes the exclusive client with it. Nothing else shares that connection.
Successful streaming responses keep bounded header timeouts but clear the
documented request `timeout.read` extension before consuming their body;
finite JSON and error bodies keep whole-body budgets enforced by cancel
scopes. The root transport tracks its exclusive responses across scopes:
closing the root also closes active observations, while closing a borrowed
scope does not cancel its siblings.

An injected `client=` is borrowed. Without `stream_client_factory=`, build-log
streams run on it (cancellation still works, since no socket is shut down);
with a factory, the factory must return a **fresh client with a nonshared
connection pool**, preserving the integration's TLS/proxy settings.

A cancelled follower re-raises the original `CancelledError` with its
`BuildLogInterruptedError(code="BUILD_LOG_CANCELED")` attached
(`errors._attach_interrupt_error`). `SyncBridge.call` surfaces that error in
place of `KeyboardInterrupt` once the cancelled task has unwound, which is how
`Sandbox.follow_build_logs` keeps the last checkpoint on Ctrl-C. On the
sync surface the `on_logs` / `on_event` callbacks run on the bridge's loop
thread, like every other callback of `Daytona`: a callback that blocks
stalls the client's other calls until it returns.
