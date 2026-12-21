# Daytona Go SDK — development

Contributor notes for `go.daytona.com/sdk/v2`. User-facing documentation is
[`README.md`](README.md) and the package docs (`go doc`); keep internal details
out of both (see [`../AGENTS.md`](../AGENTS.md)).

## Module, path and versions

- The module path is `go.daytona.com/sdk/v2`; the package name is `daytona`.
  The code lives in `sdk-go/` of daytona/clients.
- Serving `go.daytona.com/sdk` depends on the vanity-site deployment from
  [PR #688](https://github.com/daytona/clients/pull/688), which supplies
  `scripts/go-vanity-site.sh` and `.github/workflows/go-vanity-pages.yaml`.
  Its `go-import` subdirectory field (Go 1.25+) maps the path to `sdk-go/`;
  the publish preflight checks the
  deployed meta tag before creating any release tag.
- Versions are the platform versions of the other SDKs. A release `vX.Y.Z`
  also carries the tag `sdk-go/vX.Y.Z` on the same commit; Go reads only the
  prefixed tag.
- The `/v2` suffix is Go's semantic import versioning: no `go get -u` or
  `@latest` ever moves a user between `go.daytona.com/sdk/v2` and the 0.x module
  `github.com/daytona/clients/sdk-go` (released from `release/v0`, tags
  `sdk-go/v0.x.y`). **Never tag `sdk-go/v1.*`**: 0.x would read it as its own
  next version. A future major is a new path (`go.daytona.com/sdk/v3`).
- There is no v0 namespace. Go programs that still use the Daytona v0 API
  import the 0.x module next to this one; both build into one binary.

## Layout

| Path | What it is |
|---|---|
| `*.go` (package `daytona`) | The whole public API: `New`, options, `Client`, `Sandbox` and its services, models, errors and codes. Unexported helpers live next to the code that uses them. |
| `internal/gen/api`, `internal/gen/toolbox` | Wire models generated from `../contract/` by `./gen-contract.sh`. Never part of the public API. |
| `internal/...` | Self-contained machinery with its own tests (protocol clients, archive and ignore-file handling). |
| `example_test.go`, `*_example_test.go` | Runnable examples, shown by `go doc` and pkg.go.dev. |
| `e2e/` | Live tests against a Daytona deployment (build tag `e2e`). |

Files stay under 250 lines of code (blank and comment lines excluded); split by
responsibility, one type and its methods per file where possible.

`./gen-contract.sh` regenerates the wire models;
`../scripts/gen-contract-types.sh --check` fails CI when they are stale.

## API conventions

The SDK implements the same 2.x contract as the Python and TypeScript SDKs
(operations, wire behaviour, errors, wait semantics; see
[`../docs/VERSIONING.md`](../docs/VERSIONING.md)). Where the other SDKs differ
only because of their language (option bags, `Seconds` in names, async), Go
does it the Go way:

- **`context.Context` first** on every method that does I/O. Cancelling it stops
  the call, including waits; a context deadline bounds waits too.
- **Required arguments positional, optional ones in an options struct pointer
  last**: `Create(ctx, image string, opts *CreateOptions)`. `nil` means all
  defaults; a zero field means that field's default.
- **`time.Duration` for every duration** (timeouts, wait budgets, TTLs,
  intervals). Convert at the wire boundary with the same rounding as the other
  SDKs. Special values: `daytona.NoWait` (return once the server accepted the
  request), `daytona.WaitForever` (no SDK deadline; the context still applies),
  `daytona.NoTimeout` (no request or idle timeout).
- **`time.Time` for timestamps.**
- **Units in names when not bytes**: `MemoryMiB`, `DiskMiB`, `CPU` (cores).
  Byte counts are `int64`; `daytona.NoLimit` disables a size cap.
  Capacity uses integer MiB (max 2147483647), with pointer maxima. Non-pointer
  zero means unset on create. macOS floors are 4096 MiB memory and 81920 MiB
  disk. Parse, batch merge, wait re-reads and snapshot copies must preserve
  capacity, so resources read from a sandbox can be reused on create.
- **Enums are string types with constants.** Unknown server values are kept:
  the typed field holds the `...Unknown` constant and a `Raw...` field the
  server's string.
- **Models are plain structs** the caller owns; absent optional fields are zero
  values, pointers only where absent and zero differ. An optional response
  string whose absence means the same as `""` (no reason, no error, no name) is
  a plain `string`, not a `*string`.
- **Returns**: a method that reads or creates one object returns a pointer
  (`*Image`, `*DockerStatus`, `*FileInfo`); pages and iterators hold values.
  Identity snapshots (`ProcessHandle.ToJSON`, `Session.ToJSON`,
  `InterpreterContext.Identity`) are small values that round-trip through the
  matching `Connect...` method by value.
  `Sandbox.ToJSON` returns the shared credential- and URL-free
  `SandboxHandleJSON` metadata snapshot (MiB capacity, seconds for lifecycle
  budgets, verbatim wire timestamps); resume with `client.Get(ctx, json.SandboxID, nil)`.
- **Handles** (`*Sandbox`, `*ProcessHandle`, `*Session`, ...) are safe for
  concurrent use and expose data through methods. `*Sandbox` keeps its last
  observation (`ID()`, `State()`, `Info()`) and `Refresh(ctx)` re-reads it;
  `*ProcessHandle` keeps only its identity (`ID()`, `Kind()`) and reads the
  process with `Get(ctx)`.
- **Lists**: `List(ctx, opts) (*Page[T], error)` returns one page;
  `ListAll(ctx, opts) iter.Seq2[T, error]` pages through all of them.
- **Streams**: byte output goes to `io.Writer` fields (`Stdout`, `Stderr`);
  transfers take `io.Reader` / `io.Writer`; event streams are `iter.Seq2`.
- **Errors**: everything the SDK returns is (or wraps) a `*daytona.Error`
  (`StatusCode`, `Code`, `Source`, `Message`, cause via `Unwrap`):
  - `errors.Is(err, daytona.ErrSandboxNotRunning)` matches an error code;
  - `errors.Is(err, daytona.ErrNotFound)` matches the category of the error's
    kind (the Python/TypeScript class hierarchy);
  - errors with extra data are their own types (for example
    `*daytona.SandboxTerminalStateError`) and unwrap to their `*daytona.Error`;
  - invalid input is a `BAD_REQUEST` error with source `SDK`, returned before
    any request; the SDK never panics on caller input;
  - `context.Canceled` / `context.DeadlineExceeded` stay reachable.
- **No global state** besides the once-per-process `DAYTONA_API_URL` warning.
  Background goroutines end with `Client.Close` or their context. Logging goes
  through `log/slog` (`daytona.WithLogger`).
- **Tracing**: wrap the transport of `daytona.WithHTTPClient` (for example with
  `otelhttp.NewTransport`); the SDK has no tracing dependency of its own.
- **Doc comments on every exported identifier**, written for a reader who only
  has `go doc`, plus runnable examples for common tasks.

### Deliberate Go-only additions

- `Images.BuildAndWait` composes image submission and readiness waiting.
  Unbounded readiness waits in `Pull` and `BuildAndWait` still cap each server
  hold at 60 seconds and each read at 65 seconds, matching Go's artifact waiter.
  TypeScript's unbounded `pull` currently leaves individual holds unbounded.
- `ExecArgs` / `StartArgs` accept argument vectors without shell quoting.
- Transfers accept `io.Reader` / `io.Writer` for caller-owned byte streams.
- `Images.BuildFromContextReader` builds from a caller-supplied archive stream.
- `ListAll` iterators expose lazy traversal separately from single-page lists.

## Commands

```sh
go build ./... && go vet ./...
go test -race -shuffle=on -count=1 ./...      # unit tests, no network
golangci-lint run ./...
./gen-contract.sh                               # after a contract change
DAYTONA_API_KEY=... go test -tags e2e -count=1 ./e2e/...
```

From the repository root, `./e2e/run.sh go` runs the same live suite the way CI's
`e2e.yaml` does, and `./e2e/run.sh all` runs it with the Python and TypeScript
suites. `SMOKE_IMAGE`, `DAYTONA_SKIP_TOOLBOX` and `DAYTONA_SKIP_DOCKERFILE`
narrow it for deployments without those features.

## Releases

The SDK publish workflow releases the module with the other SDKs: it pushes
`sdk-go/vX.Y.Z` on the commit it publishes and asks the Go module proxy to
fetch it. The tag is the version: there is no version file and no follow-up
commit (`debug.ReadBuildInfo` reports the version for the `User-Agent`). Once
the proxy has a version it cannot be deleted, only retracted by a later one.

## Internal transport API

All area implementations live in package `daytona`; do not create a second HTTP
client, auth cache, response reader, or error hierarchy.

```go
var response wireResponse // an internal wire struct or JSONValue
err := c.api().do(ctx, apiRequest{
    Method: http.MethodPost, Path: "/sandboxes/" + segment + "/operation",
    Body: wireRequest, Result: &response,
    Query: url.Values{"wait_seconds": {"30"}},
    Headers: http.Header{"If-Match": {revision}},
    IdempotencyKey: key,
})
err = s.toolbox().do(ctx, toolboxRequest{Path: "/files", Result: &response})
```

- `apiRequest` and `toolboxRequest` share a description. Zero `Method` is GET;
  `Path` must be relative. Use `pathSegment(id)` for every path identifier.
  JSON `Body`/`Result` are encoding boundaries, never domain `any` values.
  Non-empty responses declared exactly `application/json` are checked even
  with no `Result`. With no `Result`, empty or non-JSON success bodies are
  accepted without JSON validation; a `Result` requires a non-empty JSON body.
- `Timeout` replaces the whole request budget, including auth, refresh and the
  sole 401 retry. Zero uses the client default; `NoTimeout` disables it.
  Waits/long polls must supply their own budget or `NoTimeout`.
- `do` sends an ordinary read (GET, no body, zero `Timeout`, no `OnSend`, not
  `Transfer`) again after an HTTP/2 stream reset with `INTERNAL_ERROR` or
  `REFUSED_STREAM` (`stream_reset.go`): the page reads' three attempts and
  pauses (`pageReadPause`), inside one request deadline and the caller's
  context deadline. Requests with their own `Timeout` (holds, wait slices)
  and batched rounds (`OnSend`) keep their callers' retry policies; a lone
  confirming read of a sandbox wait and `Sandbox.Refresh` are ordinary reads
  and are resent. `readPage` marks its context (`pageReadContext`) so a page
  read is sent once per walk attempt and the page keeps three reads in all.
- `MaxResponseBytes` overrides the buffered-body cap; zero uses the client
  default and `NoLimit` disables it. `ResponseBody` receives buffered raw bytes
  when needed, and `ResponseHeaders` receives a cloned header map.
- `stream(ctx, request) (*http.Response, error)` is available on both transports.
  The caller **must close `response.Body`**. Its total timeout stops at response
  headers; caller cancellation and `Client.Close` still interrupt the body.
  Set `Transfer: true` for uploads/downloads: the request timeout becomes an
  idle bound across authentication, connecting, upload, headers, and body reads.
  Streaming bodies have no total size cap.
- `BodyReader` is a one-shot upload. It is never replayed after 401.
  `BodyFactory func(context.Context) (io.ReadCloser, error)` supplies a fresh body
  for each attempt when retry is safe. Readers must unblock on cancellation;
  the HTTP transport closes acquired bodies. Prefer a context-aware closer for
  a reader backed by a potentially blocking producer.
- `s.toolbox().connectionInfo(ctx)` returns the current base URL plus identity
  and Authorization headers for a future WebSocket dialer. Dialers must preserve
  context cancellation and refuse redirects. It does not implement WebSockets.
- `newSDKError(code, status, message)`, `badRequest(message)`,
  `wrapError(cause, message)`, `transportError(ctx, cause)` and
  `errorFromResponse(response, bytes)` keep failures in the shared hierarchy.
  Extra-data errors carry `SDKError *Error` and unwrap to it. Docker status
  types needed by those errors are already defined in `errors_docker.go`.
- `field[T]`, `integerField`, `timestampField` and `parseObject` are boundary
  parsing helpers. Generated wire models may be used internally, never publicly.
  Sandbox parsing deliberately checks only fields the SDK reads: generated
  int32/UUID constraints would reject values the TypeScript boundary accepts.
  Integer response fields accept JSON `3.0` as `3`, like TypeScript; Python refuses it.
- `c.newSandbox(sandboxInit{Info: info, ToolboxURL: proxyBase})` constructs a
  handle for create/fork workers. `ToolboxURL` is an API-trusted **unscoped base**.
  `Info` is copied; `Options.ToolboxURL` is a trusted direct override. For
  API-issued initial access tokens set `FromCreate: true`, `AccessToken`
  and `AccessTokenExpiresAt` on `sandboxInit` (never on `SandboxInfo`, which
  must stay printable without leaking a credential); caller tokens are never automatically minted
  over. `Refresh` updates observations but preserves a direct URL override.
  Toolbox requests carry the sandbox token only (`sandboxCredential.bearer`),
  never the client's credential. A failed mint fails the request when the
  handle holds no still-valid token; a failed proactive refresh keeps using
  an unexpired one. A 401 whose re-mint fails surfaces the 401, except a mint
  answered 403, which surfaces the 403. `mintUnsupported` (a mint answered 405
  or 501) only stops preview links from minting ports-scoped tokens.
  A toolbox URL from the API (never `Options.ToolboxURL`) must pass
  `apiSuppliedURLAllowed` (checked as given: no ASCII control character, no
  backslash, no surrounding space, a host; then `https`, or `http` to `localhost`,
  `127.0.0.1`, `::1` as written, case aside, or under an `http` API URL); `Client.checkToolboxURL`
  refuses the others in `toolboxClient.scoped` and `signingBase`, before a
  credential is resolved. Build-context part URLs are held to the same rule in
  `contextUploadLayout`, before any part is sent.
- `checkDuration(name, value, allowed...)` validates a caller duration option:
  zero (the default) and positive values pass, each sentinel listed in
  `allowed` (`NoWait`, `WaitForever`, `NoTimeout`) passes, any other negative
  value is a `BAD_REQUEST` from the SDK naming the option. Call it for every
  `time.Duration` a caller passes, before any request.
- `*Error` keeps the identification fields; per-code server data lives in
  `Error.Details` (`ErrorDetails`). `Error()` prints
  `daytona: <message> (<code>, HTTP <status>)`; `Message` is the explanation
  alone. JSON-envelope messages remain verbatim; non-JSON fallback text has
  surrounding whitespace trimmed. A wrapped local failure includes its cause's
  text and preserves the cause for `errors.Is` and `errors.As`.
- `wireSeconds` and `wireMilliseconds` round positive durations upward;
  `boundedTimeout` treats a budget above 2,147,483.647 seconds as unbounded.
  Zero is the public option default; `NoWait`, `WaitForever`, `NoTimeout` and
  `NoLimit` are explicit, distinct sentinels.
- `paginate(ctx, initialCursor, fetch)` adapts a
  `func(context.Context, string) (*Page[T], error)` into `iter.Seq2[T, error]`.
  It stops on a repeated cursor and never fetches after the consumer breaks.
- `Client.stateSource` is a `sandboxStateSource`. Its
  `watch(ctx, sandboxID, region)` returns the observation channel, an
  idempotent release and per-watch `events.WatchLiveness`. A nil channel means
  unavailable: use API reads. The producer owns closing the channel. The
  channel carries every observation, in order, as Python's and TypeScript's
  waits judge every frame: what the consumer has not taken yet is held, in
  order, in the channel's one slot (the oldest) plus `listener.backlog` (the
  later ones, moved into the channel by `forward`), never replaced by a
  newer one, so a busy restart step still takes the stop before the start.
  That pending queue holds one entry per frame the stream sends for the id
  while its wait is busy (inside one of its own steps, a read it waits for:
  bounded by the wait's budget, or, with no deadline, by the client's
  request timeout, which bounds that unheld read, with no bound when it is
  0, and always by the caller's context); a forwarder goroutine exists only while it is non-empty,
  and `Hub.Close` abandons every forwarder (`Hub.forwarding`). A watch the
  hub ends (a not-found, a permanent endpoint) delivers its backlog before
  the channel closes; one the consumer releases drops it. A batched read's
  result reaches the wait by pointer (`batchMember.results`): a value would
  sit in every wait goroutine's frame and double its stack (about 3.5 KB a
  wait at 40,000 waits).
  Liveness includes registration time and a lock-protected snapshot of the
  current socket's last incoming frame, following routing changes. Ping/pong,
  errors and frames for other IDs count even without a state transition.
  `WatchLiveness` also carries `Resubscribe` (subscribe the id again, batched
  into the next subscribe frame) and `Reading` (true while the watch's
  session cannot decide from the socket, so the wait uses the batched reads;
  false while the socket decides; with a channel closed when that flips). The wait engine
  (`sandbox_wait_events.go`, `waitObserver`) follows the events contract's
  `client_rules`, as the README's "How waits work" states them: a target
  report decides with no read (a macOS sandbox coming up that reaches
  started, in Start, Resume, Create* or Fork, then reads
  once while budget remains, when the handle knows the class by then); while the socket decides, the sandbox is read only to
  confirm a terminal report that is not a target (any of the wait's
  terminal states, an operation's own failure states such as `started` for
  a pause, `stopped` for a resume or `stopped` / `paused` for a restart's
  last step included), live or
  held, `destroyed` included (`sandbox_wait_confirm.go`: `confirmTerminal`, one read shared
  through the client's `confirmBook` by every wait on the id, which decides;
  `confirm_batch.go`: reads that fall due within `confirmWindow` (20ms) for
  ids of one endpoint go out as one unheld batch-wait, one id per sandbox
  whatever the spellings of its reads (`groupByIdentity`: a newer report's
  read can share a window with an older one's), at most `batchMaxIDs` (200)
  sandboxes and `batchMaxIDBytes` (11,000) URL-encoded id bytes per request,
  each id charged its query-escaped length plus 3 bytes for the `%2C`
  separator (`idCost`), under the API's 12,288-byte query limit, through the batch
  reader's `read`, and a lone sandbox stays a plain `GET /sandboxes/{id}`
  (`readConfirmSolo`, its answer shared by each of its reads); an omitted id is not
  found, unknown when the answer is partial (`parseBatchItems`, the same rule
  as the batched reads: a failed-region header, an item with no usable id,
  an unrequested item whose id does not decode, or any unrequested item
  beside a requested id that does not decode); each request runs under a
  context bounded by the latest deadline among its waits when it goes out
  and cancelled when its last wait leaves (`confirmChunk`, `leave`); with no
  budget left, or when the read fails with any other error, the report
  itself is returned, for the waits it is a terminal state of (a wait whose
  target it is goes on, below). These return their own error instead: refused
  credentials (`ErrAuthentication`, `ErrForbidden`), a closed client
  (`ErrClientClosed`), the caller's cancellation or context deadline, a
  not-found (`ErrNotFound`; after a reported destroyed it confirms the
  report instead) and a response that breaks the contract (`ErrBadRequest`
  of source `SDK`, `breaksContract`) (`judge`,
  `reportDecides`: a closed client, the caller's cancellation and the
  caller's own context deadline also win over a spent budget)). A read's result belongs to the report and is
  shared; each wait judges it against its own targets (`judged` /
  `judgedReads`), so one read can end one wait and refute the report for
  another. Every wait on the report while its read is pending is a member of
  it (`confirmFetch.members`; the first starts it, the others `join`, and each
  waits with its own context and deadline, `awaitConfirm`), while a wait that
  arrives after the read finished takes its stored result instead
  (`confirmRead` through `stepShared` / `takeShared`): the read runs
  under the client's context, bounded by the latest deadline among its
  members when its request is sent, and is cancelled when its last member
  leaves (`leave`); a wait that joins a read whose last member left while
  its window is still open takes it up again (`join`, `taken`), and one the
  window already dropped answers it as cut (`dropped`), so a joiner is
  never left waiting on a read no one makes; a read cut short by that bound while a member that
  joined later still waits counts as no read for it (`answerCut`,
  `unread`), so it reads again. The re-read back-off is lengthened by
  0-20%, never shortened, drawn once per collection window
  (`confirmFetch.factor`, `confirmBatcher.random`), so reports read
  together at the same step fall due together and are gathered again. A target frame queued while a wait was busy with
  a read, newer than the report, wins over a read that would raise, and is
  decided as any target frame is (`queuedTargetWins` through `decide`: a
  macOS sandbox coming up reads once more after started, as it does after a
  target a confirming read shows, own, shared or stored, `judge`; the other
  queued frames are handled next, `queued`),
  except for a start's wait or a restart step a held target or a snapshot answering a
  subscribe sent before its confirmation began (`unconfirmedForStep`,
  applied on every path that takes a frame: `onEvent`, `queuedTargetWins`
  and `atDeadline`). Any other newer state queued meanwhile
  (`queuedSupersedes`) means the report no longer stands: the read decides
  nothing, whether it showed a target or a terminal state, and the queued
  frames decide next, as Python and TypeScript ignore a read whose
  confirmation a newer frame dropped. A confirming read refused (401, 403,
  a 404, a response that breaks the contract) takes those frames first in
  the same way (`judgeFailed`), so a 404 answering a report a newer frame
  superseded does not complete a `Delete`. No read's answer and no
  timer decides a wait before the frames the hub handed to the watch until
  then (some still on their way from the watch's backlog,
  `drainDelivered`): a batched read's answer, its failure included, is
  judged after them, each through the frame path (`onRead`,
  `judgeDelivered`), and a spent budget decides through `atDeadline`
  wherever it is found (the deadline's timer, a batched answer that arrives
  after it, a stored read reached past it, a report a newer frame no longer
  lets stand), as Python and TypeScript dispatch a frame when it arrives;
  a confirming read cut short at another member's bound takes them before
  this wait reads the report again (`await`'s `answerCut`);
  a due re-read, and the final check's LIMIT and unsent signals, take those
  frames before they start a read (`onReread`, `queueDelivered`).
  A close and a cancellation, the caller's own context deadline included,
  still win at once; the read after a macOS sandbox coming up reaches
  started decides on its own.
  A read showing a state the wait goes on through refutes the
  report for that wait (`raw status @ version`, `reportKey`): frames and held
  states repeating it decide nothing, and while it repeats it is re-read on a
  back-off of 2s, 4s, 8s and 16s, then every 30s (`confirmRereadAfter`, then
  `confirmRereadMax`), each step lengthened by 0-20% and never shortened,
  counted from when the latest read's answer arrived (`confirmFetch.answeredAt`,
  the same for every report one request read; a late wait schedules its
  re-read at `confirmReport.lastAt` plus its step, where Python and
  TypeScript count a restarted loop from the later of the answer and the
  restart: both keep every step at least as long as stated and at most one
  read per 30 s per stuck id), shared through `confirmBook` (keyed by
  `sandboxIdentity`; one `confirmReport` per report, so an older read on the
  wire never writes into a newer report). The re-reads stop when a read
  decides, when the id's last wait leaves, or when the socket reports a
  non-terminal state at least as new (`dropReport`, from `decide`). Any state
  a wait applies under any spelling of the sandbox (`decide`, a target
  included) also drops the sandbox's shared `confirmReport` when it has
  another status and is at least as new (`dropShared`, by
  `sandboxIdentity`, as Python and TypeScript drop their confirmation
  whoever receives the frame), so the same status reported again is a new
  report, read again; a read on the wire for the dropped report then decides
  nothing (`reportSuperseded`), and a terminal frame older than any state a
  wait on the sandbox applied, still queued for another wait, is no new
  report, whether or not a report was pending to drop (`confirmSandbox.applied`,
  in `newerThan`: Python and TypeScript apply frames in arrival order, so the
  newer state would already have dropped that report); a wait that reaches a stored or ready
  read once its budget is spent: a stored read that ended before the wait's
  deadline is judged as Python and TypeScript judge one when a wait
  registers (`takeShared`: a target succeeds, a terminal state no lag can
  show raises with the read's state, a refuting read leaves the wait to its
  timeout); one still on the wire, or that ended after the deadline, leaves
  the report unconfirmed for it, so it ends with the reported state
  (`reportDecides`, `answerEnded` from `awaitConfirm`), while a re-read of a
  report it already refuted ends with its timeout (`check`). A wait whose
  target is the report's state (it shares the re-reads of a refuted report
  through a repeat) is never ended by the report: a failed read decides
  nothing for it, and a spent budget is its timeout, as in Python's
  `_apply_failure`. A missing sandbox (the read's 404) is no failed read: it
  ends the wait as it ends any wait (`judge`): done for a delete
  (`missingIsDestroyed`), a confirmation of a reported `destroyed`, and
  otherwise `ErrNotFound`. A repeat of a refuted report leaves the handle as the
  read showed it (`confirmTerminal`). When the deadline fires, the frames the watch already
  delivered are taken first (`atDeadline`): a target still succeeds (a
  repeat of a refuted report is judged like the report instead,
  `standingReport`), and a
  terminal report still standing ends the wait by a stored read of it that
  ended before the deadline, else with that reported state, as
  Python and TypeScript, which dispatch a frame when it arrives, do; a newer terminal report (another status at a version no lower than
  the report's, or the same status at a higher version: `dropShared`)
  instead replaces the report being confirmed
  (`confirmTerminal`, which ignores a report older than the one it
  holds, so an older frame never stops a newer report's re-reads). At the
  final check a snapshot repeating a refuted report counts as no frame
  (`repeatedAt`). Under `confirmHeld` (`Start`'s wait, `Restart`'s steps) a
  held target re-subscribes, as does a
  step whose watch registered while a snapshot of the id was on its way
  (`WatchLiveness.Pending`, which hides the held state): a held target, or
  a snapshot whose `Update.Answered` (the send time of the subscribe it
  answers, `entry.sentAt` in the hub, paired oldest first; a per-id `LIMIT`
  drops the newest, `entry.refused`) is earlier than the confirmation,
  confirms nothing; a snapshot answering a subscribe sent since then
  decides, and so does a live event (no `Answered`), which is a new
  transition. The final check, for a bounded wait the event
  stream decides (none while the wait is a batch member: a wait read in
  batches has none), re-subscribes at min(15s, budget / 4) left (±10%, `WatchLiveness.Jitter`) and joins one unheld
  batched read (`waitObserver.unheld`: no target, the sandbox as it is now)
  only if the id's own answer to it, a snapshot (`Update.Answered` no
  earlier than the re-subscribe) or the id's own `NOT_FOUND`, does not
  arrive within min(the 10s pong deadline, half
  the budget left) of the re-subscribe going out, or the re-subscribe has
  not gone out within that window of being queued while the session has no
  open connection (`sendBy`, kept across a move before the send, and
  `checkUnsent` with `WatchLiveness.Open`: a dropped socket whose reconnect
  hangs; checked at `sendBy` and again when the Reading channel, which the
  connection's opening and closing close too, wakes the step; on an open
  connection `sendLate` waits for the send, the client's own pacing; a
  window shorter than the flush delay asks for the flush at once,
  `Resubscribe(within)` → `flushNow`; `session.flushDue` runs every flush,
  whatever asked for it, no sooner than `flushDelay` after the connection's
  last, `session.lastFlushAt`, reset on a new connection, and the loop wakes
  at that time; so a connection flushes at most once per 50ms), or that
  snapshot repeats a refuted report (`repeatedAt`); only a `LIMIT` for the id meanwhile reads
  at once (`finalCheckSchedule`; `WatchLiveness.SentAt`;
  `WatchLiveness.Limited`, which a reconnect keeps while it clears the
  socket's per-id cooldown; `finalAnswered`). Other ids' frames and pongs do
  not count, and a move to another session (`WatchLiveness.Moves`) starts the
  check over there (`checkMoved`). A `NOT_FOUND` decides the wait only when
  it is final: from a session the hub chose from a learned endpoint (the
  session's own `learned`, set when it is created or re-keyed for one; not
  the region map, so every NOT_FOUND from it is handled alike; session keys
  are `endpointKey{value, learned}`, so a learned value equal to a region
  tag is still its own session, and a re-placed id's next NOT_FOUND, on the
  region's session, is decided normally: the retry happens once) it is no
  answer: the hub forgets the region's endpoint if it still names that
  session, and moves every watched id of that region there to the region's
  session, which subscribes them in its next flush (`session.retryRegion`,
  from `dispatch.go`; the move starts each one's check over; ids of other
  regions stay, and the old session ignores later frames for the moved
  ids, which it now holds only as tombstones without listeners); otherwise one with
  `was_known=false`, for an id the hub has seen no snapshot or event of
  under that spelling (`remember`, kept per spelling, as the subscribe
  frame's `known` flag is), moves the wait to the batched reads, which match
  answers by sandbox identity and so decide the same way, and only one for a
  known id ends it (`ErrNotFound`; for `Delete`, done). A session that reads
  in batches after a failure reads until a new socket's first frame; a
  permanently unavailable one reads for good (below).
  While a session reads (three failed connects, or any next connect more
  than `readWhileConnectAway` (1s) away for a retry hint or the back-off:
  `Reading` reports true and the watch keeps its channel; the failed-connect
  count, the credential refusals and the back-off attempt reset on a
  socket's first frame, not when it opens, while the refused-mint count
  that `mintRefusedDelay` backs off by resets when a socket opens,
  `s.mints` in `socket.go`), when the
  endpoint becomes permanently unavailable (a ticket mint refused with 404,
  401, 403 or 501 `WORKLOAD_PLANE_ELSEWHERE`: `eventsFailure`) or refuses
  the credentials three times (`4401` closes in a row, `s.refusals`; the
  first two reconnect after `backoff(s.attempt)`, or the server's retry hint
  when longer, reading in batches only when that is more than
  `readWhileConnectAway` away; the third, in `failed`, sets the session
  reading, closes every existing watch's channel (`releaseAll`), so those
  waits read in batches for the rest of their wait, where the API's own 401
  or 403 ends them, and sets `retryAt` to `fallbackRetryDelay()` (60 s plus
  0-20%, 60-72 s); the worker then exits, and the session stays in
  `h.regions` with its count: a refusal does not reset it, while a
  socket's first frame, or a close or failed connect of another kind, does
  (as does a failure when the session has no watches left). A
  wait that starts before `retryAt` joins that reading session and reads in
  batches, and the worker it restarts pauses until `retryAt`, then connects;
  one that starts after it connects at once; either way the wait reads in
  batches until a frame, and a `4401` on that connect takes the count to 4, past the limit, so it releases the
  watches again and sets a new 60-72 s window. Python and TypeScript instead
  end those waits with `AuthenticationError`, or the mint's own error,
  without reading) (`releaseAll` closes the existing watches' channels; a permanently
  unavailable session also reads for good, so a watch routing later moves
  into it reads in batches, and its worker exits without minting again),
  and for events off or an endpoint already known to be permanently
  unavailable (`watch` returns a nil channel),
  the wait joins the client's batched reads (`batch_reads.go`,
  `batchReader`): `GET /sandboxes/batch-wait`, at most 200 sandboxes and an id
  budget of 11,000 bytes per request, each id charged its query-escaped
  length plus 3 bytes for the `%2C` separator (`idCost`), which keeps the
  whole query under the API's 12,288-byte limit, one batch family per (socket endpoint,
  `wait` / `wait_exact`, status) query (`batchQuery`; the endpoint is the
  learned `X-Daytona-Cell` value, else the region tag; an id whose last read
  the held query answers at once moves to the unheld query,
  `answeredAtOnce`), answers matched by `sandboxIdentity` and handed to each
  wait in order (`deliver` queues a result the wait has not taken yet in
  `batchMember.backlog`, never overwriting it, so a round that answered the
  target reaches the wait even when the next round answers first), an id omitted
  under `X-Daytona-Cells-Failed` (or next to an item that names no id, or an
  unrequested id that decodes to no identity) read again next round, a
  malformed item that names its id failing only its own wait (an item naming
  no id is skipped), a transient request failure retried next round and any
  other failing that round's waits with that error, never as a not-found (a
  404 of the request itself is `batchRouteMissing`, a 501
  `NOT_IMPLEMENTED` that does not match `ErrNotFound`),
  rounds at least 1s apart growing to 2s while nothing changed (each interval
  lengthened by 0-20%, never shortened, so 1s stays a floor; an answer that
  arrives once the next round was due, such as a held read's, the first
  renewal included, also delays that round by the lengthening, counted from
  the answer, `batchRounds.quietUntil`), merged into the
  handle by `mergeBatchItem` (a field the item carries with a non-null value
  replaces the handle's; an omitted or null one keeps it; for `error`, an
  omitted one keeps the handle's and a null clears it), a shared pause on
  the retry hint of a 429 or 503 (each other batch resuming up to 10% of it
  later, the batch that got it up to 20% later, by its own back-off
  lengthening; every 429 from batch-wait is transient, `batchReadRetryable`, while
  other reads keep `readRetryable`, where a 429 `LIMIT_EXCEEDED` is final), and the
  read back-off on transient failures. A wait that joins a batch on the wire
  either rides the request (`batchSlot.rides`: the request already carries
  its sandbox, has gone out, its hold ends within the wait's budget, and the
  wait may take an answer that predates it, `sandboxWait.mayRide`, which
  the event-stream final check's one read never may: `startReading` joins it with
  `noRide`), taking
  its answer with no re-issue (`answeredMembers`), or signals
  `batchSlot.joined`; then `readJoinable` cancels the request once 1s,
  lengthened by the round's spread (`batchRounds.spread`), has passed since it began and the round re-issues it with the newcomer. An
  answer takes the members it decides out of their batch at once
  (`batchReader.settle`, using each member's `decides`: a missing sandbox,
  or a target or terminal state of its wait), as Python and TypeScript
  settle their waits synchronously, so the next round, due within its
  lengthening (at most 0.4 s, `quietUntil`) after a read held past the next
  round's start, carries only the members
  still waiting. A new
  batch waits up to 50ms for waits registering together (`newTestClient`
  turns that off so virtual clocks advance). An item is merged into the
  handle by `acceptBatchItem` / `mergeBatchItem`: its state; every field it
  carries with a value replaces the handle's, while an omitted or null one
  keeps it; the error message follows presence instead: an omitted one keeps
  the handle's and a null clears it (the API always sends it). Rounds are timed from when each request goes out (the
  transport's `apiRequest.OnSend`), not from when they were scheduled. Test fakes written for single
  reads keep working: `helpers_test.go` `singleReads` answers a batch from
  the fake's `GET /sandboxes/{id}` handlers.
- Tests share `newFakeServer`, `writeJSON`, `jsonHandler`, `sandboxFixture` and
  `newTestClient`; see the usage comment at the top of `helpers_test.go`.
  The client helper uses `t.Setenv`, so its tests must not call `t.Parallel`.
- `go run codes_generate.go` refreshes the code constants/sentinels from the
  sibling SDK's contract-checked catalog. A drift test checks every source/code.
  Regenerate after `sdk-typescript/src/v2/codes.ts` changes.
- Drift and shared-fixture tests read files outside `sdk-go/` (`contract/`, the
  TypeScript catalog and route list, the Python and CLI fixtures). They skip
  when a file is absent, because the published module zip holds only `sdk-go/`.
  The repository's CI sets `DAYTONA_SDK_GO_REQUIRE_FIXTURES=1`, which turns a
  missing file into a failure, so a rename cannot silently disable a guard.
