# Daytona Go SDK

The Go SDK for [Daytona](https://www.daytona.com) sandboxes: create sandboxes,
run commands and code in them, move files, use git, expose ports, and build
reusable images.

```sh
go get go.daytona.com/sdk/v2
```

```go
import "go.daytona.com/sdk/v2" // package daytona
```

Go 1.26 or newer. Full API reference: `go doc go.daytona.com/sdk/v2` or
[pkg.go.dev](https://pkg.go.dev/go.daytona.com/sdk/v2).

## Quickstart

Set `DAYTONA_API_KEY`, then:

```go
package main

import (
	"context"
	"fmt"
	"log"

	"go.daytona.com/sdk/v2"
)

func main() {
	if err := run(context.Background()); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	client, err := daytona.New() // reads DAYTONA_API_KEY
	if err != nil {
		return err
	}
	defer client.Close()

	// An empty image boots the platform default image (Python 3 included),
	// where the deployment configures one.
	sandbox, err := client.Create(ctx, "", nil)
	if sandbox != nil {
		defer sandbox.Delete(context.WithoutCancel(ctx), nil)
	}
	if err != nil {
		return err
	}

	result, err := sandbox.Exec(ctx, `python3 -c "print(6 * 7)"`, nil)
	if err != nil {
		return err // the call failed; a non-zero exit code is not an error
	}
	fmt.Println(result.Reason, result.Stdout)
	return nil
}
```

Every call that talks to Daytona takes a `context.Context` first; cancelling it
stops the call, including waits. Optional settings are an options struct
pointer last; `nil` means all defaults.

Once a create or fork is accepted, its handle is returned even if the caller's
context ends the wait with an error. Delete the non-nil handle or keep it;
cleanup needs a context that has not been cancelled.
An accepted `Create*` that reports `error`, `destroying` or `destroyed` also
returns `*daytona.SandboxTerminalStateError`, even with `daytona.NoWait`.
A create may wait for capacity (see [Capacity and queueing](#capacity-and-queueing)):
one never placed before its `CreateTimeout` returns `*daytona.QueueTimeoutError`.
The caller's cancellation or context deadline is returned instead if it ends
the call.
It carries `SandboxID`, `Operation` (`"create"`), `State`, `RawState` and
`Reason`; all operations' terminal-state errors carry `SandboxID`.
Use the non-nil handle or recover it with `client.Get(ctx, failure.SandboxID, nil)`.
A name derives a stable idempotency key: repeating the same request (same
options) at the same regional API endpoint returns the same sandbox, even
after failure, until it is deleted. Changed options give 409; an explicit
idempotency key wins over the name-derived key.

## Resources

Use `Resources.MemoryMiB`, `MemoryMaxMiB`, `DiskMiB` and `DiskMaxMiB` for
integer MiB capacity on Linux and GPU creates (including creates from builds).
Linux/GPU scalar `MemoryMiB` and `DiskMiB` accept 0 (server default) or
1..2147483647. Pointer maxima accept 1..2147483647 when set; nil leaves them
unset. `MacOSResources.MemoryMiB` and `DiskMiB` have minimums of 4096 MiB and
81920 MiB respectively when set, and the same 2147483647 upper bound;
0 uses the Mac model's default size, except that `DiskMiB` 0 on a create
from a captured image uses that image's disk size.

Read capacity in MiB through `sandbox.Info().Resources`.
`sandbox.ToJSON()` includes matching `memoryMib`, `memoryMaxMib`, `diskMib`
and `diskMaxMib` fields when reported.

## Desktop

`CreateOptions.Desktop` (also through `CreateFromBuildOptions.CreateOptions`)
provisions a Linux desktop: `Environment` is `DesktopEnvironmentXFCE` or
`DesktopEnvironmentGNOME`, and `Resolution` is 1024x768, 1280x720 or
1920x1080. A zero `DesktopConfig` gives the default, XFCE at 1280x720. GNOME
needs limits of at least 2 cores and 8192 MiB (XFCE: 1 core and 2048 MiB); lower
limits return `ErrBadRequest`.

```go
cpuMax, memoryMax := 2.0, int64(8192)
sandbox, err := client.Create(ctx, "", &daytona.CreateOptions{
	Desktop: &daytona.DesktopConfig{
		Environment: daytona.DesktopEnvironmentGNOME,
		Resolution:  &daytona.DesktopResolution{Width: 1920, Height: 1080},
	},
	Resources: &daytona.Resources{CPUMax: &cpuMax, MemoryMaxMiB: &memoryMax},
})
```

Desktop creates are available only where the deployment enables them;
elsewhere the create returns `ErrFeatureNotEnabled` (403
`FEATURE_NOT_ENABLED`). `SandboxInfo.Desktop` is the desktop the sandbox was
created with (for a restored or forked sandbox, the one captured from its
source). On macOS `SandboxInfo.Desktop` is always `nil`, even if you set
`Desktop.Resolution` at creation. Use `sandbox.ComputerUse().Displays().Info(ctx)`
for the live display size.

`SandboxInfo.Desktop` is read from every response that carries it: `Get`,
`Refresh`, and `List` / `Search` items. It is nil for a sandbox without a
desktop, and on a `Create` or `Fork` handle until it is read (`Refresh`), since
those responses have no such field. A wait's batched read omits it and keeps
the value the handle has.

For macOS, set `CreateMacOSOptions.Desktop` to
`&daytona.MacOSDesktopConfig{Resolution: &daytona.DesktopResolution{Width: 1920, Height: 1080}}`.
Choose 1280×800 (default), 1600×900 or 1920×1080. The size applies to
screenshots, recordings and mouse coordinates too.
To request any size, even 1280×800, check that the reservation's `Software`
is not nil and `Software.Features` contains `MacReservationFeatureDesktopResolution`.
Otherwise leave `Desktop` nil to use the default, or choose another reservation.

## Nested virtualization

`CreateOptions.KVM` (also through `CreateFromBuildOptions.CreateOptions`)
creates the sandbox with nested virtualization: it boots with `/dev/kvm`, so it
can run virtual machines of its own (an Android emulator, a nested hypervisor).
Nil leaves the server default (false).

```go
kvm := true
sandbox, err := client.Create(ctx, "py312", &daytona.CreateOptions{KVM: &kvm})
```

The organization must have kvm sandboxes enabled; otherwise the create returns
`ErrFeatureNotEnabled` (403 `FEATURE_NOT_ENABLED`). A kvm sandbox cannot be
persistent and cannot have volumes, project secrets, a desktop or a network
policy; the API refuses such a create with `ErrBadRequest` (400
`BAD_REQUEST`). `SandboxInfo.KVM`
holds the requested value on the `Create` handle (nil when the create left it
to the default) and is read from `Get`, `Refresh`, and `List` / `Search` items.

## Persistence

Linux sandboxes are non-persistent by default. Set `CreateOptions.Persistent`
to a pointer to `true` (also through `CreateFromBuildOptions.CreateOptions`) for
persistence. When neither a per-create policy nor a project lifecycle default
overrides it, persistent Linux sandboxes pause after a 300-second lifetime.

- `Stop` / `Start` preserve disk, not memory or running processes.
  `Start` cold-boots both stopped and paused sandboxes from disk, discarding
  saved memory and processes. Use `Resume` to preserve a paused sandbox's memory.
  `Start` submits a start request without first reading the sandbox:
  it does not settle transitions, skip a running sandbox or join another start.
  The API decides whether it can start; refusals return unchanged, including
  `ErrConflict` for running or transitioning sandboxes. `NoWait` returns upon
  acceptance without any reads; otherwise it waits for started.
  `Stop` requires persistence, including on macOS, and is unavailable on GPU.
- `Pause` / `Resume` preserve disk, memory and processes.
  `Resume` requires a paused sandbox; the API refuses other states.
- `Start`, `Resume` and `Restart` may wait for capacity: the API accepts the
  call and the sandbox stays at rest (stopped, or paused for a resume) with
  `Info().StartPending` set until capacity frees up, for up to
  `LifecycleWaitOptions.QueueTimeout` (server default one day, capped by the
  deployment; `Info().StartTimeoutAt` is the deadline). When the queue gives
  up, the sandbox is back at rest with its data intact and the wait returns
  `*daytona.QueueTimeoutError`. `Stop` cancels a pending start, resume or
  restart and clears `StartPending` (a start the handle has seen pending at
  a version newer than the stop's, which came after it, stays); for a resume
  no runner took, the API
  answers the stop with paused, the sandbox stays paused with its memory,
  and `Stop` waits for paused instead of stopped. Once the handle knows an
  accepted wake's or stop's version, an observation (a frame, a read, a
  batched item or `Refresh`) older than it, or carrying no version, leaves
  `StartPending`, `StartTimeoutAt` and `LastError` as they are. With no
  such version known (a server that sends none), no observation is fenced
  off: a read or `Refresh` sets all three, and a frame or batched item
  replaces the ones it carries and keeps any it omits. Cancelling the context, closing the client or a wait running out
  never cancels anything on the server. See
  [Capacity and queueing](#capacity-and-queueing).
- `Restart` stops a running persistent Linux or Windows sandbox, keeping its
  disk (not its running processes or memory), starts it again and waits until
  it is started. `LifecycleWaitOptions.Timeout` is the wait budget, counted
  from the restart's acceptance: 60 seconds when zero, `NoWait` returns once
  the restart is accepted, and `WaitForever` waits with no deadline (the
  context still applies). How the wait ends:
  - A GPU sandbox that runs in a virtual machine reboots in place instead,
    keeping its GPUs, address and disk (not its running processes or
    memory). The API answers the restart with running, and the sandbox stays
    started throughout, so the wait does not look for a state change: it asks
    the sandbox's toolbox for its version, at most every half second, until
    it answers (the rebooted guest is up; its own setup, such as the sandbox
    user and environment, may still be finishing for a moment). A failure in
    transit (no response, a client timeout, HTTP 429 other than
    `LIMIT_EXCEEDED`, a 5xx other than 501) is asked again with backoff within the budget, and the timeout then
    wraps the last failure. A toolbox that answers that the sandbox is not
    running (`ErrSandboxNotRunning`) or that it failed to start
    (`ErrSandboxStartFailed`, the answer after a reboot that failed) is
    checked with one read of the sandbox: a state other than started (a
    reboot that failed leaves it error) returns `*SandboxTerminalStateError`
    with the sandbox's reason, else the toolbox's error is returned. A read
    older than the version the restart's answer reported (or than one the
    handle already took) is from before the reboot and is no answer: the
    handle keeps its state, the toolbox is asked again at the usual pace
    within the budget, and a timeout then wraps the toolbox's answer. Any
    other failure returns at once.
  - A waiting call refuses an answer without a `status` string with
    `ErrBadRequest` (source SDK): it does not say which restart was accepted.
    With `NoWait` its status is not checked; the wake fields it reports
    (`StartPending`, `StartTimeoutAt`) still reach `Info()`.
  - For a stop and a start, it counts started only after it has seen the
    sandbox leave it (stopping, stopped or a start state), so the started
    before the restart never ends it. When the API's answer reports the
    version its acceptance wrote, observations older than it are ignored, so
    a started at or after that version ends the wait.
  - Each step waits as [How waits work](#how-waits-work) describes (a
    terminal report is confirmed by one read while budget remains, and a
    skipped or failed read ends the wait with the reported state, except the
    failures that return their own error there: refused credentials, a
    closed client, a missing sandbox, a response that breaks the API
    contract, and the caller's cancellation or context deadline); a target
    state the events stream already held when a step began (possibly from
    before the restart) counts only once a fresh snapshot shows it (a live
    event reporting it decides at once).
  - Reaching error, destroying or destroyed returns `*SandboxTerminalStateError`; so
    does a return to stopped or paused once the wait has seen the start begin.
    Its `Operation` names the call (`start`, `stop`, `pause`, `resume`,
    `restart`, `delete` or `wait`), and the message reads
    `restart did not complete: sandbox <id> is <state>`.
  - The wait runs out (`ErrRequestTimeout`) when the start after the stop is
    refused, or fails before the wait sees it begin, and the sandbox stays
    stopped (the reason is in `Info().Error`), and when the sandbox stops and
    starts again between two of the wait's observations (reads or events).
    Reads are not always in order: a read that shows a start state before the
    stop can let the started before the restart end the wait.
  - Refusals: macOS, or a GPU sandbox that does not run in a virtual machine,
    returns `ErrNotSupportedForClass`, a sandbox that is not persistent, not
    running or already restarting `ErrConflict`, a suspended organization
    `ErrOrgSuspended`, and a project at its monthly budget
    `ErrProjectBudgetExceeded`. `ErrServiceUnavailable` (503) means the
    platform could not start the restart or, for a GPU sandbox, that a
    restart is still under way: check the sandbox (its toolbox answers again
    once the reboot is done) before retrying, since a retry reboots it
    again.
- Linux stop, start, pause, resume and fork require persistence; the
  API checks support.
- Lifecycle policies allow `delete` everywhere, `stop` on persistent non-GPU
  sandboxes, and `pause` on persistent Linux and Windows (on Windows, where
  pause is enabled for the organization). A policy deadline (`TimeoutAt`,
  `IdleTimeoutAt`) is the earliest time its action runs, not an exact time.
- Volumes are accepted on create, but sandboxes with attached volumes currently
  reject pause and fork with `ErrConflict`.
- Snapshot restores inherit the source's persistence; there is no override.

Submissions retry only `SANDBOX_TRANSITION_IN_PROGRESS` for up to 30 seconds:
`Fork` while the source is still starting, stopping or pausing;
`CaptureImage` while it is still starting (Linux, Windows) or stopping (macOS);
and `CreateSnapshot` (memory and disk) while it is still starting.
`Images.Delete` and `Snapshots.Delete` retry it when the API sends it because
the only sandboxes still referencing the artifact are being deleted (common
right after deleting a sandbox). An API that does not send that code for
deletes yet answers a plain `ErrConflict` there, which is returned at once
like any other conflict.
Other conflicts are returned immediately.
The window limits new retries; an admitted request keeps its normal request timeout.

`Search` / `SearchAll` accept `SearchSandboxesOptions.Persistent`: a pointer to
`true` selects persistent sandboxes, a pointer to `false` selects ephemeral
sandboxes, and `nil` omits the filter. `SearchSandboxesOptions.Q` is matched
word by word: a sandbox matches when any word of `Q` is a word of its name or
image reference (whole words, no prefix matching: use `NamePrefix` /
`ImageRefPrefix`), and a `Q` shaped like a sandbox ID also matches that
sandbox. Results come in `Sort` / `Order` order (creation time, newest first,
by default), not by relevance.

### Wake on request

Set `LifecyclePolicyOptions.WakeOnRequest` to a pointer to `true` when creating
a persistent Linux sandbox (from an image, build or snapshot), or through
`sandbox.UpdateLifecyclePolicy`. A pointer to `false` disables it; nil leaves
the setting unchanged on update or unspecified on create. Enabling it is
refused locally for macOS creates, image or build creates that are not
persistent, and updates to handles known to be non-Linux or ephemeral (updates
refresh unknown metadata first). A snapshot restore inherits the snapshot's
persistence, which the SDK cannot see, so the API checks that case.

With `WakeOnRequest` enabled, authenticated toolbox, SSH and private-preview
requests start a stopped sandbox or resume a paused one. Requests wait up to about 60 seconds while it wakes.
If it still needs time, `ErrSandboxWaking` (`SANDBOX_WAKING`, HTTP 503) tells
you to retry the same request. Ordinary toolbox calls do **not** automatically
retry that response. `ErrSandboxStartFailed` (`SANDBOX_START_FAILED`, HTTP 409)
reports a failed start. `Info().LifecyclePolicy.WakeOnRequest` reads the setting
(`Info().LifecyclePolicy` is nil when the handle has no policy, so check it
first); `ToJSON()` carries it in `SandboxHandleJSON.LifecyclePolicy` (a
`SandboxLifecycleJSON`) when a policy is present.

```go
enabled := true
sandbox, err := client.Create(ctx, "", &daytona.CreateOptions{
    Persistent:      &enabled,
    LifecyclePolicy: &daytona.LifecyclePolicyOptions{WakeOnRequest: &enabled},
})
if sandbox != nil {
    defer sandbox.Delete(context.WithoutCancel(ctx), nil)
}
if err != nil {
    return err
}
```

## Common tasks

**Run code.** `sandbox.Exec` runs a shell command, `sandbox.ExecArgs` an argv
without a shell, and `sandbox.RunCode` runs Python in a stateful interpreter.
A non-zero `ExitCode` is not an error; `err` means the call itself failed.

```go
res, err := sandbox.RunCode(ctx, "x = 21\nprint(x * 2)", nil)
```

In a Linux sandbox, GPU sandboxes included, the first run of a language starts
its kernel in about two seconds and needs no network access: the platform
provides `ipykernel` and Deno. Python code needs Python in the image. The
platform's Deno needs glibc, so TypeScript and JavaScript on a musl-based image
(such as Alpine) need a `deno` built for it on the image's `PATH`. A Python the
platform's `ipykernel` does not cover installs `ipykernel` from PyPI
(`pypi.org`, `files.pythonhosted.org`) on its first run, which a network
policy must allow: any Python other than CPython 3.9 to 3.14 on glibc or 3.11
to 3.13 on musl, a free-threaded build, and a Python on an image with glibc
older than 2.26. A macOS sandbox still installs the kernel on the first run of
a language, which adds a few seconds and needs those hosts reachable under a
network policy: Python installs `ipykernel` from PyPI unless the image's Python
already has it and its `venv` module, and TypeScript and JavaScript download
Deno from `dl.deno.land` unless `deno` is on the image's `PATH`. When the kernel cannot be installed or
started, `RunCode` returns `ErrKernelUnavailable` with the sandbox's setup
diagnostic in the message.

Each rich output (a plot, an HTML table, a large result) is one entry of
`Results`, and one `OnOutput` call, up to 32 MiB; a larger one is left out and
reported like the outputs below. One whose log was cut
short (a run that timed out before its whole log was read, or a log the sandbox
no longer holds from the start) cannot be decoded: it is left out and logged as
a warning through the client's logger (`WithLogger`). When the sandbox no
longer holds the start of the log, the outputs after the lost part are kept.

A context's working directory and environment are fixed when it is created
(`Interpreter().CreateContext` with `Cwd` / `Env`). A run's `Cwd` sets the
directory only for an `Isolated` run and for the context-free run that starts
the language's shared state; against a context that already exists, a
different `Cwd` returns `ErrUnsupportedOperation` and the code does not run.
A kernel that stops during a run returns the output so far with
`ProcessReasonLost`. Context-free runs start a new kernel on the next run; an
explicit context has ended, and every later run in it returns
`ErrSessionEnded` until you delete it (`Close`) and create it again.

**Metadata after create.** A handle from `Create*` holds only what the create
response reports. A create returns with no wait and no read when the response
already reports the sandbox started, with `NoWait`, or when refused attempts,
retry pauses and the server's hold used up a finite wait; otherwise its wait
reads only as every wait does (see "Durations and waits"), and those reads fill
the handle in. A handle from
`Fork` holds the fork's detail read, made before its wait unless `NoWait`; a
fork wait decided by a target event adds no read. Call `sandbox.Refresh(ctx)`
before reading `Info().Resources`, labels or other detail fields when no read
has reported them.
`Info().SSHGatewayHost` / `SSHGatewayPort` name the SSH gateway of the
sandbox's region (reported by `Get` and `Refresh`; list and search items may
omit them, leaving them empty and zero, and a `Create` / `Fork` handle has none
until a read, so call `Refresh` first): connect with
`ssh -p <port> '<sandbox id>#<token>@<host>'` and a token from
`CreateAccessToken` granting `ssh`.

**Files.** Paths are inside the sandbox.

```go
err = sandbox.FS().WriteFile(ctx, "/home/daytona/data.csv", []byte("1\n2\n"), nil)
data, err := sandbox.FS().ReadFile(ctx, "/home/daytona/data.csv", nil)
err = sandbox.FS().UploadFile(ctx, "local.csv", "/home/daytona/local.csv", nil)
err = sandbox.FS().DownloadFile(ctx, "/home/daytona/result.txt", "result.txt", nil)
```

`Upload` and `Download` stream from an `io.Reader` / to an `io.Writer`.
`DownloadFile` onto a local directory, or a symbolic link to one, returns `ErrBadRequest`
(`localPath must not be a directory`) before any request. `ReadText` of content
that is not valid UTF-8 returns `ErrBadRequest` naming the path; read such a
file with `ReadFile`. `ReadMany` reads each path once and returns one entry per
path, in `Files` or in `Errors`, under the path as you passed it (a Windows
sandbox's backslash spelling is mapped back to it); a file that fails while it
is sent is in `Errors` only. A response that answers a path that was not asked
for, answers a path twice (other than a file followed by its error), leaves one
out, has a part without a name or with malformed headers, or carries data after
its end returns `ErrBadRequest`.

**Git.**

```go
git := sandbox.Git()
err = git.Clone(ctx, "https://github.com/octocat/Hello-World", "/home/daytona/repo", nil)
err = git.CreateBranch(ctx, "/home/daytona/repo", "feature")
err = git.CheckoutBranch(ctx, "/home/daytona/repo", "feature")
err = git.Add(ctx, "/home/daytona/repo", []string{"NOTES.md"})
_, err = git.Commit(ctx, "/home/daytona/repo", "Add notes",
	&daytona.GitCommitOptions{Author: "Ada", Email: "ada@example.com"})
history, err := git.History(ctx, "/home/daytona/repo")
```

**A public URL for a port.** Start a server in the sandbox, then expose the
port publicly; the URL opens without credentials.

```go
_, err = sandbox.Process().Start(ctx, "python3 -m http.server 8080", nil)
if err != nil {
	return err
}
endpoint, err := sandbox.Ports().Expose(ctx, 8080, &daytona.ExposePortOptions{Public: true})
if err != nil {
	return err
}
fmt.Println(endpoint.URL)
```

`Ports().PreviewLink` preserves the endpoint's visibility (public endpoints have
no token). `Ports().SignedPreviewLink` returns a token-bearing private link:

```go
link, err := sandbox.Ports().SignedPreviewLink(ctx, 8080,
	&daytona.SignedPreviewLinkOptions{ExpiresIn: 5 * time.Minute})
```

Pass `nil` options or zero `ExpiresIn` for the server's default lifetime.

**Delegated access and Sandbox MCP.** `CreateAccessToken` mints a credential
for one sandbox without changing the handle's own authentication. For an
agent framework, use:

```go
endpoint, err := sandbox.MCPEndpoint(ctx, &daytona.MCPEndpointOptions{
	TTL: 15 * time.Minute,
})
if err != nil {
	return err
}
// Pass endpoint.URL and endpoint.Headers to a Streamable HTTP MCP client.
// Set its call timeout to endpoint.RecommendedTimeout (660 seconds).
```

The sandbox's region must serve the Sandbox MCP at its toolbox URL plus
`/mcp`; a region without it answers 403 or 404. Minting an endpoint does
not check availability.

The toolbox URL the API returns is used over `https` only (plain `http` only
for `localhost`, `127.0.0.1` and `[::1]`, or when your API URL itself uses
`http`); any other fails toolbox calls, signed file URLs and `MCPEndpoint`
with `ErrBadRequest` before anything is sent. Build-context part URLs follow
the same rule. A `GetSandboxOptions.ToolboxURL` you pass yourself is used as
given.

The helper grants exactly `toolbox:exec` and `toolbox:fs`, with no preview
ports. Its eight tools are `sandbox_exec`, `sandbox_process_list`,
`sandbox_process_logs`, `sandbox_process_kill`, `sandbox_read_file`,
`sandbox_write_file`, `sandbox_edit_file` and `sandbox_list_files`.
It cannot create sandboxes or mint preview, upload or download links; your
backend makes those links with its own credential.

Set an explicit client approval policy for `sandbox_exec`,
`sandbox_process_kill`, `sandbox_write_file` and `sandbox_edit_file`:
tool annotations alone do not guarantee approval prompts. Use the returned
660-second recommended timeout, not a framework's shorter default. Long
commands return a process ID to follow. To wait longer than the normal
45-second call deadline, send an MCP progress token (`_meta.progressToken`)
with the tool call and set `wait_seconds` to the desired wait, at most 600;
without a progress token the server keeps its 45-second deadline.

`TTL` must be whole seconds, at most one hour. Nil options or a zero `TTL`
omit the lifetime and use the deployment default (normally one hour).
Ask for a new endpoint before `ExpiresAt` for longer runs. A delegated token
lives until its expiry even if its minting API key is revoked, plus any
server clock-skew allowance. It cannot renew itself or resume a paused
sandbox: resume with your backend credential before handing it to an agent,
unless the sandbox is configured to wake on request.
Never log `Headers` or pass a project API key to Sandbox MCP.

For fewer tools, use `CreateAccessToken` with explicit `Operations` containing
`toolbox:fs`, `toolbox:exec` or both, and `Ports: []int{}`. Never omit
`Operations` or use the bare `toolbox` wildcard for MCP: older deployments
must refuse the request rather than pass it into the sandbox. Connect with
the `URL` of an endpoint from `MCPEndpoint` and the narrower token's
`AccessToken` as the bearer (`Authorization: Bearer <token>`), in place of the
endpoint's `Headers`. The URL does not depend on the token, so mint that
endpoint with a short `TTL`: its own broader token goes unused. The narrower
token lives for the `TTL` you give `CreateAccessToken` (zero keeps the
deployment default). File-only
access is not a code-execution boundary inside the guest: a written script
can be run by a later process. When connecting multiple sandbox servers,
namespace their identically named tools in your framework.

**Images.** Use `CreateFromBuild` to build an anonymous image and boot a
sandbox in one call:

```go
sandbox, err := client.CreateFromBuild(ctx,
	daytona.NewImageBuilder("python:3.12-slim").PipInstall("six==1.17.0"),
	&daytona.CreateFromBuildOptions{
		CreateOptions: daytona.CreateOptions{Wait: time.Minute},
		BuildTimeout:  4 * time.Minute,
		IdleExpiry:    time.Hour,
	})
if sandbox != nil {
	defer sandbox.Delete(context.WithoutCancel(ctx), nil)
}
if err != nil {
	return err
}
// Use sandbox.Exec; sandbox.Info().Image.ID identifies the built image.
```

All create options are checked before the billed build. The shared `CPUArch` type
provides `CPUArchAMD64` and `CPUArchARM64` for both sandbox and image options.
`Region` and `CPUArch` apply to both stages. To choose the region a build or
import runs in elsewhere, set `BuildImageOptions.BuilderSandbox`
(`BuilderSandbox{Region: "<region>"}`); `BuildImageOptions.Region` is
deprecated and works as before, and naming two different regions returns
`ErrBadRequest`. The `Region` and `AvailableIn` of an `Image` or a `Snapshot`
are deprecated too, because the Daytona API will stop returning them; they are
`""` and nil when it does not. To choose where a sandbox runs, set the region
when you create it. If you chose a region when you made the image or snapshot,
keep that value and use it. `BuildTimeout` bounds readiness
separately (zero or `WaitForever` means no SDK deadline); the sandbox then
receives its full `Wait`.
Build failures return `*ImageBuildFailedError` without creating a sandbox.
A suspended organization (`ErrOrgSuspended`) or a project at its monthly budget
(`ErrProjectBudgetExceeded`) refuses a new Dockerfile build, also in
`Images().Build`, `BuildFromContext`, `BuildFromContextReader` and
`BuildAndWait`; a bare registry builder is an import, which starts no build and
is not refused (only the sandbox create can refuse it).
An exhausted `BuildTimeout` returns `*ImageBuildTimeoutError` (it matches
`ErrRequestTimeout`), whose `ImageID` names the image that keeps building.
Spending the create budget while the image is queued or pending, or finding
less than one second left when it is ready, also returns
`*ImageBuildTimeoutError` with `ImageID` and creates no sandbox.
A build no builder took before the image's own create timeout fails with the
error `queue_timed_out`: the wait returns `*ImageBuildTimeoutError` with
`Reason` `"queue_timed_out"` and the message `image build of <id> timed out
waiting for a builder (queue_timed_out)`, to which `CreateFromBuild` adds
`; no sandbox was created`. `BuildImageOptions.CreateTimeout` sets that
timeout on `Images().Build` and the calls built on it (`BuildAndWait`,
`BuildFromContext`, `BuildFromContextReader`); it is sent only when set, and an
explicit zero returns `ErrBadRequest` before a request. `Image.BuildStartedAt` and `Image.QueueWait` report when a
builder took the build and how long it waited.
Anonymous images expire under their idle-retention policy.

For a Dockerfile build, an explicit positive `CreateTimeout` is one budget for
the image's wait for a builder plus the sandbox's wait for capacity. The build's
reported run time is not counted; when the image reports no last build, the
whole image wait counts. Omitting it leaves the server default, and `WaitForever` the server
maximum, for the sandbox step only. If the image's wait
uses up that budget, `*ImageBuildTimeoutError` is returned without creating a
sandbox.
An explicit zero `CreateTimeout` returns `ErrBadRequest` before build
submission, for any builder.
For a bare registry import, only `BuildTimeout` bounds the image wait; the full
create timeout applies to the sandbox step.

To keep the image for reuse, use `Images().BuildAndWait` instead. You can also
import a registry image once with `Images().Pull`, then create from its name or ID:

```go
image, err := client.Images().BuildAndWait(ctx,
	daytona.NewImageBuilder("python:3.12-slim").PipInstall("pandas"),
	&daytona.BuildImageWaitOptions{BuildImageOptions: daytona.BuildImageOptions{Name: "py-pandas"}})
if err != nil {
	return err
}
sandbox, err := client.Create(ctx, image.ID, nil)
if sandbox != nil {
	defer sandbox.Delete(context.WithoutCancel(ctx), nil)
}
if err != nil {
	return err
}
// ...
```

Delete the image only after its sandboxes have been deleted.

**Image build history.** Each build is one run of an image's Dockerfile on a
dedicated builder. `Image.LastBuild` is the image's newest build (nil for an
image that was not built from a Dockerfile, such as a registry import or a
platform image); `Images().ListBuilds` returns one page of an image's builds,
newest first, by its ID or name, and `ListBuildsAll` walks every page:

```go
for build, err := range client.Images().ListBuildsAll(ctx, "py-pandas", nil) {
	if err != nil {
		return err
	}
	fmt.Println(build.ID, build.Status, build.Cause, build.Duration, build.Error)
}
```

A failed build's `Cause` says who caused it: `ImageBuildCauseBuildCommand`,
`ImageBuildCauseBuildDeadline` or `ImageBuildCauseImageTooLarge` (the
Dockerfile or the image size), or `ImageBuildCausePlatform`; a build that
failed because of the platform is not charged (`*Billable` is false). A value a
later API adds maps to the `...Unknown` constant, with the API's value on
`RawStatus`, `RawCause` or `RawChargeStatus`. Where the API serves image
search, `List` reads `LastBuild` from the search index, so it can briefly lag
a build that just started or ended; elsewhere `List` and `Get` read it at
once. A value that is one image's ID and another image's name is ambiguous:
`ListBuilds` and `ListBuildsAll` return an error matching `ErrBadRequest`
(400, `BAD_REQUEST`), so pass the ID.

**Private registries.** `client.Registries()` stores the credentials image
pulls and builds use to reach a private registry. `List`, `ListAll` and `Get`
return metadata only: passwords are write-only and never returned.

```go
_, err = client.Registries().Set(ctx, "ghcr.io", &daytona.SetRegistryOptions{
	Username: "octo", Password: token, Kind: daytona.RegistryKindGHCR,
})
```

`Set` replaces the whole credential in one request, so `Kind` is required
(`RegistryKindBasic` for a plain username and password) and a nil
`Description` leaves the credential without one. `RegistryKindECRRole` takes
an IAM role ARN as `Username` and no password. Daytona Cloud does not serve
the single-credential read yet: until it does, `Get` returns `ErrNotFound` even
for a credential that exists, so find one with `List` or `ListAll` instead. `SetRegistryOptions` redacts
the password under `fmt`, `log/slog` and `encoding/json`.

**Bucket volumes.** To mount an S3 bucket you own, create a bucket volume for
it, then attach it through `CreateOptions.Volumes`:

```go
volume, err := client.Volumes().Create(ctx, "corp-data", &daytona.CreateVolumeOptions{
	Bucket: &daytona.BucketOptions{
		Name: "corp-data", Region: "eu-west-1",
		// Two project secrets holding the bucket's keys, or RoleARN instead.
		AccessKeySecret: "AWS_KEY", SecretKeySecret: "AWS_SECRET",
	},
})
```

`RoleARN` (an IAM role the platform assumes, AWS buckets only) replaces the
two secret names; giving both, one secret name alone, or `SizeGiB` with a
bucket returns `ErrBadRequest` before any request.

**Secrets.** Environment variables hold their values in plain text inside the
sandbox. `Env` on the create options can be read by any code in the sandbox;
`sandbox.UpdateEnv` by every process, PTY and session started after it; and
the `Env` of a process, session, PTY, code run or interpreter context by that
process, session or context and everything it starts. Anything that code logs
or uploads can carry it too.

For a credential the sandbox's code sends to an HTTPS API, use a project
secret instead. `client.Secrets().Set` stores the value (write-only: it is
never returned) with the hosts it may be sent to, and `Secrets` on the options
of `Create`, `CreateFromBuild`, `CreateMacOS`, `CreateWindows` and `CreateGPU` attaches it to a
sandbox; `CreateFromSnapshot` takes none, and a GB10 GPU sandbox takes neither
`Env` nor `Secrets` yet. Attaching needs the `read:secrets` permission. Each
secret is injected under an environment variable of its own name, or under one
you choose with `SecretAttachments`
(`SandboxSecretAttachment{Name: "GITHUB_TOKEN", Env: "GH_TOKEN"}`), where the
platform supports aliases. That variable holds a placeholder: Daytona
puts the real value in its place only in outbound HTTPS requests to the
secret's allowed domains, so the value never enters the sandbox. Plain HTTP
requests and other hosts do not get it. List only the hosts that need the
value in `SetSecretOptions.AllowedDomains`, which must not be empty:
`[]string{"*"}` lets the value reach any verified HTTPS host, including one
that compromised code in the sandbox controls.

```go
if _, err := client.Secrets().Set(ctx, "GITHUB_TOKEN", token, &daytona.SetSecretOptions{
	AllowedDomains: []string{"api.github.com"},
}); err != nil {
	return err
}
sandbox, err := client.Create(ctx, "py312", &daytona.CreateOptions{Secrets: []string{"GITHUB_TOKEN"}})
if err != nil {
	return err
}
// Code in the sandbox reads $GITHUB_TOKEN as usual; here the sandbox shell expands it:
res, err := sandbox.Exec(ctx, `curl -H "Authorization: Bearer $GITHUB_TOKEN" https://api.github.com/user`, nil)
if err != nil {
	return err
}
fmt.Println(res.Stdout)
```

`CreateOptions.Secrets` attaches project secrets by name;
`SecretAttachments` (not both) takes `SandboxSecretAttachment{Name, Env}`
values instead, and `sandbox.ReplaceSecretAttachments` replaces them later
with the same `IfMatch` rule as `ReplaceSecrets`. An empty `Env` sends no
alias. An alias other than the secret's name needs server support for aliases.
`SandboxSecretsInfo.Bindings` (from `GetSecrets` and both replacements) lists
each attached secret with the environment variable it is injected under
(`SandboxSecretBinding{Name, Env}`); it is empty when the response carries
none, which is also what an API that does not report bindings gives.

**Outbound proxy.** `NetworkPolicySpec.OutboundProxy` sends a sandbox's web
egress through an HTTP or HTTPS forward proxy, on create using
`CreateOptions.NetworkPolicy` or `CreateMacOSOptions.NetworkPolicy`, and
with `sandbox.UpdateNetworkPolicy`.
`CredentialsSecret` names a project secret holding `username:password`, sent
to the proxy and never into the sandbox; it needs an `https` URL, which the
SDK checks before sending, and an empty one means no credentials. The
secret's allowed domains must include the proxy host (`["*"]` for an IP
address host), or the API refuses it. An update replaces the whole policy:
repeat the rules you want to keep. A nil `OutboundProxy` removes the proxy.
`GetNetworkPolicy` reports it as
`NetworkPolicy.OutboundProxy` with the normalized URL, nil when egress is not
proxied. The proxy works on Linux and macOS where support is enabled. If
removal on macOS matches `ErrMacosOutboundProxyRemovalRequiresStop` through
`errors.Is`, stop a persistent sandbox, read its current policy and ETag,
then retry the removal. An ephemeral sandbox cannot stop; create a
replacement without the proxy. Adding a proxy returns `ErrBadRequest`
when macOS proxy support is disabled, or `ErrServiceUnavailable` when the
outbound proxy feature is disabled.

**All outbound TCP on macOS.** Set `TransparentTCP: true` in
`OutboundProxySpec` to send SSH, database connections and other TCP traffic
through the proxy without configuring each client. DNS lookups return
stand-in addresses and the proxy resolves the names. Other traffic, including
UDP, is blocked. Port 80 accepts only HTTP and port 443 only TLS with a server
name, so SSH on port 443 closes. Enabling this on a running sandbox closes
its open connections.

Use an existing reservation whose `Software` is not nil and whose
`Software.Features` contains `MacReservationFeatureOutboundProxyTransparentTCP`
(`outbound_proxy_transparent_tcp`).
`Reservation: "new"` is rejected and auto-reserve is unavailable. Do not
attach volumes. These limits also apply to copies of disks that received
stand-in addresses, even after opting out. Omit `AllowDomains`, `AllowCIDRs`
and `PassthroughDomains`.
`BlockAll` defaults to true in this mode and cannot be false. **To turn off
`TransparentTCP` and still block direct connections, explicitly keep
`BlockAll` set to true in the replacement policy.** Omitting both opens
direct access.

**TLS passthrough.** `NetworkPolicySpec.PassthroughDomains` lists entries of
`AllowDomains` whose HTTPS connections on TCP port 443 are relayed without TLS
termination (HTTPS on any other port is terminated):
HTTP on them is not inspected and secrets are never substituted on them.
Passthrough routes by the TLS server name alone, so a destination that shares
a TLS endpoint with other hosts can be used for domain fronting: treat an
entry as an allowance for that server name, not an HTTP host restriction. Nil
or empty terminates every allowed domain. The API refuses an
entry that is not in `AllowDomains` or that overlaps an attached secret's
allowed domains, and returns `ErrServiceUnavailable` where no capacity in the
region supports it yet. `GetNetworkPolicy` reports them as
`NetworkPolicy.PassthroughDomains`.

```go
domains := []string{"pypi.org"} // the rules to keep: an update replaces them all
info, err := sandbox.UpdateNetworkPolicy(ctx, daytona.NetworkPolicySpec{
	AllowDomains:  &domains,
	OutboundProxy: &daytona.OutboundProxySpec{
		URL: "https://proxy.example.com:8443", CredentialsSecret: "PROXY_CREDENTIALS",
	},
}, &daytona.IfMatchOptions{IfMatch: current.ETag})
```

## Windows sandboxes

`client.CreateWindows(ctx, image, opts)` (`POST /sandboxes/windows`) creates a
Windows sandbox from a Windows image name or `img_` ID. The options work as on
`Create`; there is no `Volumes`, `User`, `Desktop`, `KVM`, `CPUArch` or
`CPUType`.

```go
persistent := true
sandbox, err := client.CreateWindows(ctx, "<windows-image>", &daytona.CreateWindowsOptions{
	Resources:  &daytona.Resources{CPU: 2, MemoryMiB: 8192},
	Persistent: &persistent,
})
if sandbox != nil {
	// An accepted create returns the handle even when its wait fails.
	defer sandbox.Delete(context.WithoutCancel(ctx), nil)
}
if err != nil {
	return err
}
```

`CPUMax` is at most 16 cores, which is also the default. With `Persistent` the
disk survives `Stop` and `Start`. A lifecycle policy can stop a persistent
Windows sandbox, and pause it where the organization has Windows pause enabled;
`WakeOnRequest` is Linux only. The API refuses a network policy's
`OutboundProxy` and `PassthroughDomains` with `ErrBadRequest`. While domain rules
are not available on Windows sandboxes, it also refuses `AllowDomains`, and any
network policy together with secrets. An operation a Windows sandbox does not support returns
`ErrNotSupportedForClass`. Windows sandboxes must be enabled for the
organization; otherwise the API returns `ErrFeatureNotEnabled`.

## GPU sandboxes

`client.CreateGPU(ctx, image, opts)` (`POST /sandboxes/gpu`) creates a sandbox
with GPUs passed through, from a registered image name or `img_` ID.
`CreateGPUOptions.GPUType` lists the types in order of preference
(`GPUTypeGB10`, `GPUTypeH100`, `GPUTypeRTXPro6000`, `GPUTypeT4`, or any other name as a
`GPUType`, sent unchanged); nil uses the platform's default type. `GPUCount` is the number of
GPUs (zero sends the default 1). The API checks types and counts and returns
`ErrBadRequest` naming the valid values. The other options work as on
`Create`.

GPU sandboxes are never persistent: `Stop`, `Start` and `Pause` do not apply
to them, a lifecycle policy that stops or pauses is refused, and there is no
`Persistent`, `Spot`, `CPUArch` or `CPUType`. Delete a GPU sandbox when you
are done with it.

```go
func runOnGPU(ctx context.Context, client *daytona.Client) error {
	sandbox, err := client.CreateGPU(ctx, "img_abc", &daytona.CreateGPUOptions{
		GPUType: []daytona.GPUType{daytona.GPUTypeGB10},
		Region:  "<region>",
	})
	if sandbox != nil {
		// An accepted create returns the handle even when its wait fails.
		defer sandbox.Delete(context.WithoutCancel(ctx), nil)
	}
	if err != nil {
		return err
	}
	result, err := sandbox.Exec(ctx, "nvidia-smi", nil)
	if err != nil {
		return err
	}
	fmt.Println(result.Stdout)
	if err = sandbox.Refresh(ctx); err != nil {
		return err
	}
	info := sandbox.Info()
	fmt.Println(info.Class, info.GPUType) // linux gb10
	return nil
}
```

`GPUTypeGB10` is a whole NVIDIA DGX Spark. The API currently refuses a GB10
create whose `GPUCount` is not 1, whose `GPUType` lists GB10 beside another
type, or whose image was not imported from a registry
(`client.Images().Pull`), and a GB10 sandbox takes no `Env`, `Secrets`,
`SecretAttachments`, `User`, `Ports` or `Volumes` yet. A Spark runs one
sandbox at a time: when every Spark in the region holds one, the create
returns `ErrServiceUnavailable` (503), which is retryable; retry after one is
deleted.

The handle a create returns has an empty `Info().Class` until a read reports
the class (`Refresh`, or a read made by its wait). The SDK does not guess it,
because it can depend on the type: `SandboxClassGPU` for passed-through
cards, while a GB10 sandbox is expected to report `SandboxClassLinux`, as the
platform runs a DGX Spark sandbox as a Linux sandbox. One SDK check uses the
class: a sandbox of class `SandboxClassGPU` cannot be forked, so a waiting
`Fork` reads the class first when it is not known and refuses a GPU one,
while `Wait: NoWait` sends the request unchecked and the API decides.
`Info().GPUCount` is nil until a read reports it, and 0 is a reported count,
which Linux and macOS sandboxes may report; a DGX Spark sandbox reports 1.
`Info().GPUType` is the type the sandbox was placed on (`GPUTypeH100`, or
`GPUTypeGB10` for a DGX Spark; with a preference list, the type it got); a type
this SDK does not list is kept as reported. It is empty until a read reports
it, for a sandbox without GPUs, while a GPU sandbox is not yet placed on a
machine, and when the API reports an empty type.

Some GPU capacity is offered only in a region that contains other locations:
`daytona region list --class gpu` (`GET /regions`) lists the regions that
declare GPU support, plus any that declare no classes, which may run any; a GPU
create can name one of these whose AVAILABLE is `true`, and that region's row
in `GET /gpu-catalog` covers only the locations inside it that have no row of
their own.
`Info().Region` is the region the sandbox reports, read
from the create response as soon as `CreateGPU` returns (an API that sends
none leaves the requested region, else the ID's region tag), so a GPU sandbox
can report such a containing region. The tag at the end of a sandbox ID is
opaque: read the region from `Info().Region`, never from the ID.

GPU sandboxes must be enabled for the organization; otherwise the API returns
`ErrFeatureNotEnabled`. While the organization's GPU access is under review
it returns `ErrGPUAccessUnderReview` (an `ErrForbidden`), and without a paid
balance that covers GPU usage `ErrInsufficientBalance` (402).

## Errors

Every error an SDK call returns is, or wraps, a `*daytona.Error`. Match a
category or a specific code with `errors.Is`, and read details with `errors.As`.
Streams that implement `io.Reader` follow its contract instead:
`PTYConnection.Read` returns `io.EOF`, unwrapped, when the terminal closes
normally, and an `ErrConnection` error when the connection is lost or the
sandbox refuses the replay cursor given to `Attach` (`PTYAttachOptions.Cursor`).
`PTY.Create` delivers the terminal's output from its start (with
`KeepLogs: ProcessKeepLogsNone` the sandbox drops the log when the process
ends, so the output of one that ends before the connection opens is not
delivered); `Attach` without a cursor carries live output only.

```go
if errors.Is(err, daytona.ErrNotFound) { /* any 404 */ }
if errors.Is(err, daytona.ErrSandboxNotRunning) { /* one specific code */ }
if errors.Is(err, daytona.ErrSandboxTransitionInProgress) { /* retry window exhausted */ }

var apiErr *daytona.Error
if errors.As(err, &apiErr) {
	fmt.Println(apiErr.Code, apiErr.StatusCode, apiErr.Message)
}
```

Every `ListAll` (and `SearchAll`, `ListEndpointsAll`) reads a page again after
a transient failure: a dropped connection, or an HTTP 429 (other than
`LIMIT_EXCEEDED`), 502, 503 or 504. A page gets at most three reads, and a
retry waits at least as long as the server's retry hint (`RetryAfter`, from the
error body or the `Retry-After` header); a hint above 10 seconds ends the walk
at once, without a retry. The `*daytona.Error` the walk itself yields carries
`PageCursor`, the cursor of the page that failed (empty for the first page):
pass it as `Cursor` to the same call to resume with that page, after the items
already yielded. A context cancelled between pages carries the next page's
cursor; one cancelled while a page's items are being yielded carries none,
since that page was partly consumed.

`FindByName` reads each of its pages with the same retry. It has no `Cursor`
option and returns every match or an error, so retry a failed lookup by
calling it again.

A plain read (a GET such as `Images.Get` or `Sandbox.Refresh`, not a
readiness hold, wait, stream or file transfer) is sent again when the server
resets its HTTP/2 stream with `INTERNAL_ERROR` or `REFUSED_STREAM`: at most
three reads, pausing about 0.5 then 1 second, all within one request timeout
and the context's deadline. The last reset is returned as an `ErrConnection`
error. A page read of a walk leaves this to the walk's own retry, so a page
still gets at most three reads. Requests that change something are never sent
again after a reset.

`Fork`, `CaptureImage` and `CreateSnapshot` retry only
`ErrSandboxTransitionInProgress` for up to 30 seconds from the first attempt.
The API's retry delay is clamped to 1–5 seconds; other conflicts are returned
immediately. Caller cancellation, deadlines and client closure interrupt retries.
Fork's readiness wait keeps its separate budget.

`Create`, `CreateFromSnapshot`, `CreateMacOS`, `CreateWindows`, `CreateGPU`, the sandbox stage
of `CreateFromBuild`, and `Start` / `Resume` (handles and by ID) retry HTTP 503
refusals with any code and HTTP 429 except `LIMIT_EXCEEDED`. Refused attempts
and retry pauses reduce the readiness budget, 60 seconds by default;
the accepted request's duration does not.
`NoWait` disables these retries; `WaitForever` removes the SDK deadline.
A server body or `Retry-After` hint, including zero, sets the pause; without
one, retries pause 1 second, doubling to at most 10 seconds. If the whole pause
would leave no budget for another attempt, the last refusal returns unchanged.
An admitted request keeps the same request timeout it would have without retries and the caller context, and its actual outcome is returned even
if it outlasts the retry budget.
Transport failures and other statuses are not retried by this policy.
Create attempts reuse an identical body and idempotency key and retain their
server hold; the response's hold cap also reduces readiness. Image building
uses its separate budget and is never resubmitted by this retry policy.
`Start` and `Resume` attempts send the same `QueueTimeout`; the wait follows
the attempt the API accepted. `Restart` is never retried.

### Capacity and queueing

Waiting for capacity is normal. A create may be accepted as `queued` (HTTP
202) and placed when capacity frees up, within `CreateTimeout`, whose server
default is the organization's default queue timeout when one is set,
otherwise one day; a start, resume or restart waits within
`LifecycleWaitOptions.QueueTimeout` (server default one day) the same way. No queue position or
estimate is reported. A short timeout (for example 10 to 30 seconds) is the
fail-fast choice for callers that fail over to another region.

Work the queue gave up on returns `*daytona.QueueTimeoutError`. It embeds
`*daytona.SandboxTerminalStateError`, so `errors.As` finds either, and
`errors.Is` matches both `ErrConflict` and `ErrTimeout`; `TimeoutAt` is the
deadline that passed.

```go
var queued *daytona.QueueTimeoutError
if errors.As(err, &queued) { /* no capacity in time: retry, or try another region */ }
```

- A create never placed in time: `create of sandbox <id> timed out in the
  queue (queue_timed_out)`. The sandbox stays readable as failed for a day; a
  retry with the same idempotency key within one hour returns that same
  failed sandbox and the same error, so retry elsewhere with a new key, or
  delete it first. A create placed but not booted in time returns
  `*SandboxTerminalStateError` with `Reason` `boot_timed_out` instead.
  `Delete` cancels a queued create.
- A start, resume or restart no capacity took in time: `<operation> of
  sandbox <id> timed out in the queue; the sandbox is <state>`, with the
  sandbox back at rest and `Info().LastError` `SandboxLastErrorQueueTimeout`.
  A wait whose own budget runs out first returns `ErrRequestTimeout` with
  `sandbox <id> is still waiting to start; it will start when capacity frees
  up, or call Stop to cancel`.
- `LIMIT_EXCEEDED` (429) is never retried. Today it reports the running quota
  (`LimitName` names it). Once work above the quota queues, it is returned only
  when the queued backlog is also full (`LimitName` `max_queued_vms`), so do
  not rely on it firing at the running quota.
- `ListAll` and `SearchAll` of sandboxes return up to the running quota plus
  ten times that in queued sandboxes, plus a day of creates that timed out in
  the queue.

## Durations and waits

Every duration is a `time.Duration`:

- Sandbox create, fork, lifecycle operations and `Sandbox.Wait` wait up to
  60 seconds by default. `daytona.NoWait` skips waiting where supported;
  `daytona.WaitForever` removes the SDK's wait deadline. When `Sandbox.Wait`
  or a lifecycle operation returns nil, `State()` reports the target it
  observed; a failed wait keeps the last observed state, which need not be a
  target. `NoWait` reports only acceptance, leaving the handle's cached state
  unchanged. They wait as described in [How waits work](#how-waits-work).
  `Start`, `Resume`, and the waits of `Create*` and `Fork` read a macOS
  sandbox once more after it is reported started, while budget remains, for
  the boot mode and the reservation (`Client.Start` / `Client.Resume` by ID
  know the class only when a read during the wait reported it): a failed
  read keeps the observed success, and a read that shows another state
  decides (destroying, destroyed or error return
  `*daytona.SandboxTerminalStateError` at once; any other state, such as
  stopped or paused, keeps the wait polling until the deadline). `Start`'s
  wait differs in one way: a started the events stream already held before
  the request may predate it, so it ends the wait only once the snapshot of
  a fresh subscribe (or a live event) shows it. When the API's answer to a
  `Start`, `Resume` or `Restart` reports the version its acceptance wrote,
  the wait ignores older observations, keeps going while the sandbox is at
  rest with `StartPending` set, and ends when the server sends it back to
  rest (`*daytona.QueueTimeoutError` for the queue's timeout, else
  `*daytona.SandboxTerminalStateError`). An events frame saying so is
  provisional: one read of the sandbox confirms it and decides instead. The
  read decides by what it shows, at whatever version: started ends the wait
  with success, back at rest with no start pending ends it as above, and
  the start still pending (or a read from before the wake) leaves the wait
  going on the events and reads that follow. A read that fails leaves the
  frame to decide, and so does a budget spent before the read can be made.
  When no events stream decides such a wait, it joins the batched reads
  described in [How waits work](#how-waits-work), in rounds that are never
  held (a hold for started need not end when the sandbox goes back to
  rest). A batched item decides it by its own `StartPending`, `LastError`
  and `StartTimeoutAt` only when it carries `start_pending` at a version
  above 0; an item without `start_pending` (an older server) or at version
  0, a failed batched read, and an answer that omits the sandbox decide
  nothing, and the wait reads the sandbox on its own with one
  `GET /sandboxes/{id}` that is not held, which decides instead (a failed
  one is retried after the next batched answer, once its backoff or the
  server's `RetryAfter` has passed). The same holds for the confirming
  reads of an events frame: such a wait takes a batched confirming read
  only when its item carries those fields, else it reads the sandbox
  itself, and with no budget left for that read the frame decides (or, if
  the wait's own read already refuted it, the wait times out). Without that version (an older
  server, or an answer at version 0), an accepted `Start` with a finite wait budget that stays stopped
  or paused runs out that budget, counted from acceptance less refused
  attempts and retry pauses, instead of
  reporting either as a terminal failure. A failed `Pause` (the sandbox returns to
  started) returns `*daytona.SandboxTerminalStateError` once that state is
  confirmed, as [How waits work](#how-waits-work) describes (up to one
  30-second held read later without the events stream). `Resume` of a paused macOS
  sandbox whose Mac reservation is ending returns
  `daytona.ErrNoActiveReservation`.
- `Images.BuildAndWait` has no readiness deadline by default. Its `Timeout`
  starts after build submission and the initial lookup, excluding local
  archiving and upload. `Images.Pull` also has no deadline by default; its
  `Timeout` covers submission, lookup and readiness together.
- A recursive remove or a search over a large tree can take longer than the
  request timeout. `FileSystem.Remove`, `Grep`, `Glob`, `Replace` and `Chmod`
  therefore take a `Timeout` option (`RemoveFileOptions`, `FileSearchOptions`,
  `ReplaceOptions`, `FilePermissionsOptions`) that replaces the request timeout
  for that call. Zero keeps the request timeout; `daytona.NoTimeout`, or a
  duration above 2,147,483.647 seconds, means no limit. Any other negative
  value returns `ErrBadRequest` before a request is sent. A timeout ends the
  call, not the work in the sandbox.
- `Exec`, `ExecArgs`, `Run`, `RunArgs` and `Session.Run` with `Stdout` or
  `Stderr` writers follow the output on a log stream. A stream that delivers nothing
  for 45 seconds is treated as dropped and resumed after the last event, so a
  network path that drops quiet connections does not hold the run until its
  `Timeout`. A stream that drops (a connection that fails or resets, a stream
  cut before its end, the client's own request timeout, HTTP 429 other than
  `LIMIT_EXCEEDED`, or a 5xx other than 501) is resumed after the last event
  too, after a backoff of 200 ms doubling to 5 s (or the server's retry hint
  when longer), up to three times in a row without a new event. `RunCode` with
  writers or callbacks resumes a dropped stream the same way, but not a quiet
  one. When the `Timeout` ends, the SDK first reads the retained log
  (up to eight pages, each an ordinary request bounded by the request
  timeout), then checks the process with one read bounded at 5 seconds; if
  that check succeeds and the process already ended, the run reports how it
  ended rather than `timed_out`.
- Once the process has ended, `Exec`, `ExecArgs`, `Run`, `RunArgs` and
  `Session.Run` without writers (whose create's inline page counts as the
  first), and `RunCode` without writers or callbacks, read its log a page at
  a time. That read ends at the log's end or at a position it has already
  read, and stops at 4,096 pages or 256 MiB of frame data, far above what a
  sandbox keeps of one process's log: past either it returns
  `ErrPayloadTooLarge` (code `PAYLOAD_TOO_LARGE`, source `SDK`) with the
  frames read before the page that crossed the limit and the result's
  `Reason` unknown, so the partial output is never reported as a complete
  run. A run that timed out reads at most eight pages instead. The runs with
  writers or callbacks follow a stream; once the create or the stream reports
  the end (or, for `RunCode`, the wait does), the stream, resumes included,
  has 10 seconds to finish, after which it is closed and the rest of the log
  is read by pages with the same limits. Output a background child writes
  more than 10 seconds after the process ended is therefore not part of the
  result. Events the stream delivers after the end count toward 4,096,000
  events and 256 MiB of frame data; past either the run returns the same
  error without writing the event that passed. Read such a log with
  `ProcessHandle.LogPage` a page at a time, or follow it with `StreamLogs`. A `PTYConnection` that reads the log of a
  process that ended before it opened stops after its first page at the same
  limits (4,096 pages, 256 MiB of decoded bytes) with the same error.
- Ordinary requests time out after 60 seconds by default
  (`daytona.WithRequestTimeout`); transfers use that as an idle timeout.
  `FileSystem.Move` takes `&daytona.MoveOptions{Timeout: ...}` to replace it
  for one move: zero keeps the request timeout, and `daytona.NoTimeout` or a
  duration above 2,147,483.647 seconds means no limit. A move to another file
  system is a copy in the sandbox. A move that timed out or failed is not
  retried (only a 401, refused before anything moves, is re-sent once with a
  fresh token), and a timeout ends the call, not the move; check the destination
  before moving again.
- Process runs without `Stdout` / `Stderr` writers (`Exec`, `Run`, `RunArgs`,
  `Session.Run`) and `ProcessHandle.Wait` wait in rounds: the sandbox holds
  each request for at most 30 seconds (its read is bounded at 35 seconds),
  whatever the `Timeout` (or `WaitForever` / `daytona.NoTimeout`), so a
  dropped quiet connection costs one retried round, not the whole wait. A run with `Stdout` or
  `Stderr` set follows its output on one log stream for the whole run,
  bounded only by `Timeout` and the context. The request that starts a
  process is never retried.
- Waits that read the server (sandbox waits, `Docker.WaitUntilReady`,
  `Images.Get` / `Snapshots.Get` with `Wait` and a positive `Timeout`, the
  readiness waits of `Images.Pull`, `Images.BuildAndWait` and
  `CreateFromBuild`) retry a read that fails transiently (no response, a
  client read timeout, HTTP 429 other than `daytona.ErrLimitExceeded`, or a
  5xx other than 501) with backoff (200 ms doubling to 5 s, or the server's
  `RetryAfter` when longer) within the same budget, and never sooner than the
  wait's own poll spacing (for batched sandbox reads 1 s, growing to 2 s as
  described next; for the reads after a macOS sandbox was seen reaching
  started, 200 ms doubling to 2 s; 500 ms for Docker; 1 s for image and
  snapshot readiness). Sandbox waits that no events stream can decide (the
  stream off or unavailable) are read together (a `Start`, `Resume` or
  `Restart` whose answer reported its version only in rounds that are not
  held; see above), up to 200 sandboxes and
  11,000 bytes of URL-encoded ids per request (each id counted with its
  3-byte `%2C` separator, under the API's 12,288-byte query limit);
  successive batched reads start at least 1 s apart;
  the spacing grows to 2 s while none of the batch's sandboxes changes, and
  returns to 1 s when one does. A read the server held past the next one's
  start is followed after that read's lengthening (at most 0.4 s), counted
  from its answer. A 429 or 503 with `RetryAfter` holds every
  batch of the client back until it has passed; one without it holds its
  batch until the next round. The fallback batch rounds retry a transient
  failure within the budget; the confirming reads and the final check's read
  do not (see "How waits work").
  The timeout then wraps the last failed read. A wait without a deadline
  keeps retrying until the server answers,
  the context ends or the client is closed. `Images.Get` / `Snapshots.Get`
  with `Wait` but no `Timeout` make a single server-default hold and do not
  retry. Any other failure returns at once. The one read of an event-stream wait's
  final check (see [How waits work](#how-waits-work)) is not retried: a
  transient failure of it leaves the wait to time out, and the timeout then
  wraps that failure.

The caller's context always applies, including to unbounded waits.

### How waits work

Every sandbox wait (`Sandbox.Wait`, the lifecycle methods, and the waits of
`Create*` and `Fork`) follows these rules; the rest of this README points here.

- **A target state** the sandbox events stream reports ends the wait with no
  further request. When `Start`, `Resume`, `Create*` or `Fork` sees a
  sandbox reach started,
  and the handle knows the sandbox is macOS when that target arrives, it
  then reads it once,
  while budget remains, for its boot mode and reservation (a fork that
  ends paused or stopped is not read, nor is any target of `Sandbox.Wait`; `Start` or `Resume` on a handle built
  from an id alone knows the class only when a read during the wait reported it). That read can
  change the outcome: when it shows another state, a terminal state no lag
  can show (`destroyed`, `error`, or `destroying`) returns
  `*daytona.SandboxTerminalStateError`, and any other state (a read behind the event, or a later
  transition) keeps the wait polling under the same budget. When the read
  fails, the observed success stands, unless the client was closed or the
  call cancelled.
- **A terminal state that is not the target** (`error`, `destroying`,
  `destroyed`, or the state an operation fails on, such as `started` for a
  pause or `stopped` for a resume), whether the stream reports it live or
  already held it when the wait began, is provisional until the platform
  commits it. One read of the sandbox, made while budget remains and shared
  by every wait on that sandbox in the client (whichever stream it follows;
  a wait that joins a read already sent is decided by its answer, unless it
  outlives the bound that read went out with and that bound cuts it short:
  then it reads again under its own budget), confirms it, and that read decides, for each wait by its own
  targets: a target ends the wait, a
  terminal state no lag can show (or the reported one again) returns
  `*daytona.SandboxTerminalStateError` with the read's state and reason, and
  any other state refutes the report, so the wait stays on the stream and
  frames repeating that report decide nothing, for any wait on the sandbox (also one whose target that state is, which judges the read instead). While the stream keeps
  repeating a refuted report, it is read again on a back-off of 2 s, 4 s,
  8 s and 16 s, then every 30 s (each lengthened by a random 0–20%, never
  shortened, one draw shared by every sandbox read together (by the requests of one collection window), so those at the same step fall due together and are read together again; counted from when the last read's answer arrived), shared the same way and batched the same way as the first read: a
  read can predate the platform's commit, and the
  commit of a status the stream already shows sends nothing new. The
  re-reads stop when the stream applies a frame at least as new as the
  report with another wire status, or with the same status and a higher
  version (`failed@8` after `failed@7` ends them too, and is confirmed
  afresh), a read decides, or the last wait the report would end
  or fail ends (the stream decides the others); a wait the report would end
  or fail that starts while it still repeats starts them again.
  When there is no budget left for the confirming read, or the read fails
  with any other error, a wait the report would fail ends with
  `*daytona.SandboxTerminalStateError` for the reported state. A wait whose
  target is the reported state (it joined a repeat of a refuted report) is
  never ended by the report: a failed read decides nothing for it, and it
  goes on to its own deadline. Some failures of the read end waits with
  their own error instead: refused credentials (`daytona.ErrAuthentication`,
  `daytona.ErrForbidden`) and a closed client (`daytona.ErrClientClosed`)
  end the waits reading through that client (the others read again through
  theirs); a missing sandbox (`daytona.ErrNotFound`, except after a reported
  `destroyed`, which it confirms) and a response that breaks the API
  contract (`daytona.ErrBadRequest`) end every wait on the report; the caller's cancellation or context deadline
  during the read ends the wait with the context's error. `Create*` and
  `Fork` keep the accepted handle, with their error rules below. A wait whose
  target is `destroyed` (`Delete`) ends on a reported `destroyed` with no
  read, and `destroying` is not terminal for it.
  A wait keeps taking frames while its confirming read is out: a target
  newer than the report, or one that corrects it at its own version, ends
  the wait at once, without waiting for the read or the budget.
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
  `daytona.ErrNotFound` (for `Delete`, done, the handle then destroyed).
- **A target state the stream already held** when the wait began ends the
  wait as it is (a macOS sandbox those calls see reach started is still
  read once for its boot mode and reservation, as above), except in
  `Start`'s wait and the steps of `Restart`: there a held target counts only
  once a fresh snapshot from the stream confirms it, since it may be from
  before the start or restart (a live event
  reporting the target, a new transition, decides at once). A held state that
  repeats a report a confirming read refuted decides nothing, for any wait:
  the new wait is judged by that read instead.
- **A spent budget** returns `daytona.ErrRequestTimeout`, except while a terminal report is
  still unconfirmed: then the wait ends with that reported state
  (`*daytona.SandboxTerminalStateError`). The handle keeps the last state it was told.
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
  with the next flush. The client flushes subscribes at most every 50 ms on
  each stream; a flush sends its subscribes and its unsubscribes in frames
  of at most 1,000 ids and 65,536 bytes. In every load measured with
  sandbox ids up to 87 characters, no frame was refused by the server's
  frame bucket (longer ids split a flush into more frames). That read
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
  and is retried; three failed connects in a row, after which the stream
  is tried again 60–72 s later, or after the server's retry hint when that
  is longer; or the stream refusing the credential three times in a row
  (three closes with code `4401` in a row; the stream's first frame, or a
  close or failed connect of another kind, starts the count again, while a
  refused stream ticket (429) leaves it as it is), after which the stream's
  waits move to the batched reads for the rest of their wait, where the
  API's own 401 or 403 ends them, and the stream is tried again 60–72 s
  later only for waits that start after that (a wait that starts sooner
  reads in batches too; a refusal does not reset the count, so a `4401` on
  that connect, with no frame and no close or failed connect of another
  kind in between, moves its waits to the batched reads at once; the first two `4401`
  closes are retried after the reconnect back-off, with no batched reads
  unless a server retry hint puts the next connect more than 1 s away); or
  a stream ticket
  refused with 401 or 403,
  after which the stream is not tried again and the reads surface the
  API's own answer), that stream's waits (every wait, with events off) are read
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
  request's answer, with no re-issue. `Start`'s wait, a step of `Restart`, and a wait that
  fails on a state the sandbox was in before the call (such as `started`
  for a pause or `stopped` for a `Resume`), never take such an answer, since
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
  (`daytona.ErrNotFound`; for a delete, done, the handle then `destroyed`), unless the answer could not cover every
  region or carried an item naming no sandbox (or no known one), or an item
  the request did not ask for while one of its ids is not a spelling the
  client can match to the answer (a UUID, plain, hyphenated, braced or as
  `urn:uuid:`, or the base58 sandbox id): then it is
  read again in the next round. A request that fails transiently (see
  below; here every 429 counts as transient)
  is retried in the next round; any other failure ends the waits it read with
  that error, never as a missing sandbox (a 404 of the request itself, from
  an API or a proxy that serves no batched reads, is a 501
  `NOT_IMPLEMENTED`, `daytona.ErrNotImplemented`, not a not-found). The event-stream final check's one read is the
  exception: it is never retried (see above), and once sent it is had even
  if the stream stops deciding, or recovers, before its answer; the batched
  reads follow it only if no stream can decide then.
- **A sandbox id too long for any request** (more than 10,997 encoded
  bytes), and **an id of another kind** (a volume, image, snapshot or
  function id: `vol_`, `img_`, `snap_` or `fn_` with a well-formed body,
  optionally followed by `-` and a region tag), are refused with
  `daytona.ErrBadRequest`, whether or not a region tag follows, by every wait and
  lifecycle call before any request: such an id never shares a batched read
  with other waits.
- **`Create*`** return the accepted handle and `*daytona.SandboxTerminalStateError`
  when the create response or wait reports `error`, `destroying` or `destroyed`
  (`*daytona.QueueTimeoutError` for a create the queue gave up on).
  A terminal response fails at once, even with `NoWait` or a spent server hold,
  unless the caller's cancellation or context deadline ends the call; that
  context error is returned instead.
  A sandbox not found during the wait reports `destroyed` with an empty
  `RawState`, since no final wire status is known. The error's `Operation` is
  `"create"` and its `SandboxID` identifies the accepted sandbox. A spent
  budget or any other SDK read error still returns the last observed handle
  with a nil error; check `State()` or `Info()` before using it.
- **`Fork`** keeps returning its handle with a nil error when its wait ends
  with an SDK error (a terminal state, a spent budget or a failed read).
  Wait on the handle (for example `Sandbox.Wait`) to get the error.
  Both create and fork preserve the caller's cancellation or context deadline.

The handle takes a reported error message verbatim (a report without one
clears it); its other fields, the timestamps and lifecycle-policy deadlines
included, stay as of the last read (`Refresh` reloads them).

## Configuration

`daytona.New` reads the environment; options override it:

| Option | Environment | |
|---|---|---|
| `WithAPIKey` | `DAYTONA_API_KEY` | project API key |
| `WithJWTToken` + `WithProjectID` | `DAYTONA_JWT_TOKEN`, `DAYTONA_PROJECT_ID` | user token scoped to a project |
| — | `DAYTONA_V2_API_URL` | API endpoint (default Daytona Cloud) |
| `WithRequestTimeout`, `WithMaxResponseBytes`, `WithHTTPClient`, `WithLogger`, `WithSandboxEvents` | | transport tuning |

For tracing, pass an instrumented client: `daytona.WithHTTPClient(&http.Client{Transport: otelhttp.NewTransport(http.DefaultTransport)})`.
That traces the SDK's own requests in your program; it has no effect on code
running in a sandbox (next section).

## Telemetry from code in a sandbox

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

```go
res, err := sandbox.Exec(ctx, `OTEL_EXPORTER_OTLP_ENDPOINT="$DAYTONA_OTEL_ENDPOINT" `+
	`OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf ./app`, nil)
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
  it, one resumed from a pause taken before it, or one created (`CreateFromSnapshot`)
  or forked from a memory snapshot captured before it. Check with `env` in
  the sandbox. A program you opt in sets both variables itself, as above, so
  it is unaffected; to keep another program from exporting, unset them for
  it (`env -u OTEL_EXPORTER_OTLP_ENDPOINT -u OTEL_EXPORTER_OTLP_PROTOCOL …`).
  Booting the sandbox fresh, by stopping and starting it or with
  `Restart`, or capturing the snapshot again, should leave them unset; check
  with `env` afterwards.

## Versions and the 0.x SDK

This module carries the Daytona platform version (`v2.X.Y`, the same as the
Python and TypeScript SDKs). `go get -u` never moves code between it and the
0.x Go SDK (`github.com/daytona/clients/sdk-go`), which keeps working for the
Daytona v0 API. A program can use both: import the 0.x package under an alias,
for example `daytonav0 "github.com/daytona/clients/sdk-go/pkg/daytona"`.
