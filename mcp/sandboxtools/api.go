// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ErrBodyLimit signals a response larger than the requested byte limit.
var ErrBodyLimit = errors.New("daemon response exceeds the body limit")

// Daemon is the tools' only connection to a sandbox. Do follows no redirects,
// honors ctx, and bounds body reads with ErrBodyLimit rather than silent EOF.
// req.URL contains only a path and query. Non-daemon answers use OutcomeError.
type Daemon interface {
	Do(ctx context.Context, req *http.Request, limit int64, opts DoOptions) (*http.Response, error)
	QuietReads() bool
}

// DoOptions are one request's options.
type DoOptions struct {
	// Quiet selects a read that holds no activity, wakes nothing, and never
	// waits for a starting sandbox. Use it only when Daemon.QuietReads reports
	// true.
	Quiet bool
	// QueryAtSend, when set, gives the request's query as of the moment it is
	// sent. A Daemon calls it right before sending, after any wait of its own
	// for the sandbox (for its route, or to wake it), and sends its result in
	// place of the request's query, so a time budget in the query counts from
	// when the request leaves. A Daemon that ignores it sends the request's
	// query, which was current when the request was built.
	QueryAtSend func() url.Values
}

// Delivery describes whether a failed request could have reached the daemon.
type Delivery int

const (
	// DeliveryUnknown is the conservative zero value; it forbids mutation replay.
	DeliveryUnknown Delivery = iota
	// NotDelivered means the request was rejected before reaching the daemon.
	NotDelivered
)

// OutcomeError represents a failure outside the daemon's response.
type OutcomeError struct {
	Status        int
	Code, Message string
	Delivery      Delivery
}

func (e *OutcomeError) Error() string { return e.Code + ": " + e.Message }

// OS is the operating system confirmed by the server, never by the guest.
type OS string

// Operating systems supported by the sandbox tool contract.
const (
	OSUnknown OS = ""
	OSLinux   OS = "linux"
	OSWindows OS = "windows"
	OSMacOS   OS = "macos"
)

// Grant selects the toolbox operation groups admitted by a credential.
type Grant struct{ Exec, FS bool }

// Hold is the runner's process-activity capability known to the server.
type Hold int

// Process-activity hold capabilities.
const (
	HoldOff Hold = iota
	HoldOn
	HoldUnknown
)

// Env is the trusted context of one sandbox call.
type Env struct {
	// SandboxID and Route identify the sandbox State keeps cached metadata
	// and scheduled process cleanup for: one canonical ID of the sandbox, as
	// the platform resolved or a verified credential names it (never the
	// caller's spelling of it), and the toolbox route that reaches it, so a
	// different sandbox, or the same one after it moved, shares nothing.
	SandboxID string
	Route     string
	Daemon    Daemon
	OS        OS
	Grant     Grant
	Hold      Hold
	// CredentialExpiry, when set, is when the credential the Daemon sends
	// expires. Waits end five seconds before it, as they do before the call's
	// deadline, so a waiting call hands its process over while the credential
	// is still valid. Requests are not cut by it.
	CredentialExpiry time.Time
}

// ProgressFunc reports progress on the original call's notification stream.
type ProgressFunc func(ctx context.Context, progress float64, message string)

// Result is the tool response and the delivery evidence needed by its server.
type Result struct {
	Tool      *mcp.CallToolResult
	Code      string
	Outcome   *OutcomeError
	Delivered bool
	release   func()
}

// Release returns an image-result slot after the caller has sent the result.
func (r Result) Release() {
	if r.release != nil {
		r.release()
	}
}

func (r Result) withRelease(release func()) Result {
	r.release = sync.OnceFunc(release)
	return r
}

// Activity determines the instructions' idle-timeout guidance.
type Activity string

// Activity policies rendered by the instruction template.
const (
	ActivityProcess Activity = "process"
	ActivityCalls   Activity = "calls"
	ActivityUnknown Activity = "unknown"
)

// ToolSet determines which tool groups instructions may mention.
type ToolSet string

// Tool groups available to the current credential.
const (
	ToolsBoth ToolSet = "both"
	ToolsExec ToolSet = "exec"
	ToolsFS   ToolSet = "fs"
	ToolsNone ToolSet = "none"
)

// InstructionInputs contains trusted selectors, never guest-authored text.
type InstructionInputs struct {
	OS       OS
	Tools    ToolSet
	Workdir  bool
	Activity Activity
	Links    bool
}

type toolHandler func(context.Context, *call, json.RawMessage) Result

// handlers is populated by each implementation's init function. Definitions
// remain independent so the published contract cannot silently lose a tool.
var handlers = map[string]toolHandler{}
