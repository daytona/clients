# MCP module development

## Server integration

Create one `sandboxtools.State` per server process. The server resolves a
call's `Env`, removes the project-mode `sandbox` argument, and applies
`CallDeadline` before calling `Run`. `Env.OS` and `Env.Grant` come from the
server, not the guest. `Env.SandboxID` and `Env.Route` are the sandbox ID the
API resolved for the caller and its toolbox route, never the caller's
argument as written: the state keys its metadata cache and its process
cleanup schedule by them, and they are shared by every connection of the
process. Call `State.ForgetSandbox(id)` with the resolved ID when the
sandbox changes state, moves or is deleted.

Use `Register(server, handler, withSandbox)` to install the contract. It
checks every definition for a handler before registering any tool, so a
partial implementation cannot silently expose an unusable contract.

After sending a result, call `Result.Release()`. Image slots remain held
through serialization and transmission; releasing inside the tool handler
is too early. The method is idempotent. Close the state after serving has
stopped to cancel and join cleanup work.

`ProgressFor(request, onError)` binds progress to the request's session and
token. Pass the original request context (or its child); the HTTP transport
uses it to select the originating response stream.

Set the SDK's `SetCacheable` callback to `CacheScope = "private"` and
`TTLMs = 60000`. Set dynamic instructions on initialize/discover results
in receiving middleware, leaving static server instructions empty.

## Handler extension points

Each tool implementation registers its handler in `init`:

```go
handlers["sandbox_read_file"] = readFile
```

The shared signature is:

```go
type toolHandler func(context.Context, *call, json.RawMessage) Result
```

`Run` validates the published input schema and grant before dispatch. Decode
into a typed input with `decodeArgs`. Use the following shared operations:

- `c.do(ctx, requestSpec)` constructs relative daemon requests and records
  mutation delivery. Always close successful response bodies.
- `c.failure(err)` distinguishes trusted outcome/local codes from guest
  codes. Guest errors never populate trusted error metadata.
- `parsePath(value, limit)` and `c.resolvePath(ctx, parsed)` validate and
  resolve guest paths. `c.state.sandboxInfo(ctx, c.env)` shares bounded
  metadata reads; `instructionInputs(c.env, info)` selects activity guidance.
- `textResult`, `structuredResult`, `toolError`, and `withinJSONBudget`
  implement result shapes and budgets.
- `waitBudget`, `waitMilliseconds`, and `startProgress` preserve the
  five-second reserve. A zero daemon wait is unbounded: use at least one
  millisecond for create and skip a wait that has no budget. A request that
  carries a wait also sets `requestSpec.QueryAtSend` to compute it again
  when it is sent, so a `Daemon` that first waits for a starting or waking
  sandbox sends what is left (`DoOptions.QueryAtSend`). No request holds
  longer than `waitRound` (30 s): a longer wait is a `processWait` that goes
  on in `/wait` rounds (`waitRounds`), as the SDKs wait. `Env.CredentialExpiry`
  bounds waits as the call's deadline does, so a waiting call hands its
  process over while the credential the `Daemon` sends is still valid.
- Attach process cleanup to the result's release callback and invoke
  `c.state.afterProcessCall(ctx, c.env, cleanup)`. The callback takes
  `(context.Context, DoOptions) error`; use its context and quiet option.
  The scheduler supplies the five-second lifetime and bounded LRU throttle.
  It never schedules trailing work for a non-quiet daemon.

The streaming scanner is shared by directory, process and log readers:

```go
func newJSONScanner(io.Reader) *jsonScanner
func (*jsonScanner) object(func(key string) error) error
func (*jsonScanner) array(func() error) error
func (*jsonScanner) value(limit int) (json.RawMessage, error)
func (*jsonScanner) stringPrefix(chars int) (string, error)
func (*jsonScanner) skip() error
func (*jsonScanner) finish() error
```

Callbacks consume exactly one value. `value` bounds both raw length and
buffer capacity before retaining bytes. Prefix reads validate discarded
tails without buffering them. `skip` is only for explicitly discardable
fields; unknown values still require a limit. Call `finish` at the top level.
Reader errors, including `ErrBodyLimit`, remain distinguishable from
`errJSONValueLimit`, so a log reader can retain its last whole frame.

Route budgets are 12 MiB for log/create pages, 64 MiB for streamed lists,
8 MiB for a process record, and 1 MiB for other JSON. Per-value limits are
8 KiB for directory entries, 96 KiB for log data and 1 KiB for other frame
members, and 64 KiB for process members. Keep only the first 200 characters
of command/code/argument text.

## Contract and checks

The golden is the SDK's actual `tools/list` plus owned error catalogs.
Update it with `go test ./sandboxtools -run TestContractGolden -update`.
Compare released and proposed contracts with
`go run ./internal/compatcheck OLD NEW`.

Run `go build ./...`, `go vet ./...`,
`go test -race -shuffle=on -count=1 ./...`, and
`golangci-lint run ./...`. Fuzz the scanner separately.

SDK v1.9.0 raw `Server.AddTool` does not validate arguments or results.
Its JSON unmarshal depth ceiling is 1,000; the scanner uses the same ceiling.
Argument validation decodes the arguments into maps and slices for the schema
check, which for 4 MiB of tiny values holds about 20 times the bytes, so it
scans them first with `maxValues` set and refuses more than 16,384 values
(`errJSONValueCount`). The SDK decodes a request's `_meta` the same way before
any tool runs, so a server also bounds the values of the whole request body.
Handlers decode the arguments as sent. The schema check counts `5.0` and
`1e1` as integers, which encoding/json puts into an int field only when written
`5` and `10`, so integer inputs are `wholeNumber`: any spelling of an integer
that fits in an int64, read exactly from its digits. A fraction however small
is refused there, though the schema check, reading float64s, may round it
away. A decode failure is `BAD_REQUEST`. Encode anything that carries caller
text with `compactJSON`: `json.Marshal` writes each `<`, `>` and `&` as six
bytes. U+2028 and U+2029 take six bytes either way (three in UTF-8), so text
of them at most doubles. A 403 without a Daytona error came from in front of
the toolbox (a web firewall that refuses some file names in the `path`
argument); its tool error says so and, with the exec grant, points at
`sandbox_exec`.
Client structured-result numbers decode as `json.Number` by default.
Cache scope defaults to public unless overridden, and false-valued boolean
annotations are emitted.

`ResultCharacters` counts text plus compact UTF-8 structured JSON without
HTML escaping. This is a content budget, not a wire-byte budget: the SDK's
`CallToolResult.MarshalJSON` HTML-escapes even raw structured JSON on the wire.
Counting that transport expansion would make a permitted 4,096-character path
containing `<` impossible to return after an acknowledged write.

## SDK v1.9.0 verification

References below are in `github.com/modelcontextprotocol/go-sdk` v1.9.0.

| Surface | Verified behavior | Source |
|---|---|---|
| Raw registration | `Server.AddTool` accepts marshalable object schemas; handlers own argument/output validation | `mcp/server.go:315-385`, `mcp/tool.go:18-31` |
| Calls | Raw arguments are `json.RawMessage`; tool errors use `CallToolResult.IsError` with no Go error | `mcp/protocol.go:309-443` |
| Progress | Copy the original progress token and retain the originating request context/session | `mcp/server.go:1645-1650`, `mcp/shared.go:580-599` |
| Caches | Unset scope becomes public; `SetCacheable` covers discovery and lists, not tool results | `mcp/server.go:197-203,1169-1183`, `mcp/protocol.go:1246-1292` |
| Middleware | Receiving middleware can replace initialize/discover instructions; `HasParams` is new in 1.9 | `mcp/server.go:2101-2117`, `mcp/shared.go:769-791` |
| HTTP cancellation | `PropagateRequestCancellation` defaults off and applies to revision `2026-07-28` | `mcp/streamable.go:227-235,457-460` |
| JSON depth | A new unmarshal guard limits depth to 1,000; the scanner matches it | `internal/json/json.go:17-24,56-84` |
| Structured numbers | Client decoding now uses `json.Number` by default | `mcp/protocol.go:469-499` |
| Annotations | False boolean hints are emitted; the old `hintomitempty` debug switch is gone | `mcp/protocol.go:2094-2098` |
| Result lifetime | Serialization precedes connection `Write`; there is no public after-send server hook | `internal/jsonrpc2/conn.go:733-770`, `mcp/transport.go:224-240` |
| JSON escaping | The result marshaler HTML-escapes even raw structured content | `mcp/protocol.go:451-466` |

`context.AfterFunc` on a handler context is not a general release hook:
ordinary completion cancels that context after `Write`, but peer cancellation
can cancel it while the handler is still running. Likewise, HTTP handler return
can precede a cancelled tool handler's completion. A server adapter must bind
release to its response-send/abandonment lifecycle, not merely to handler return.
