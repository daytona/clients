// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"io"
	"maps"
	"time"
)

// RunCodeOptions configures code execution. Nil selects the shared Python kernel.
// A writer or callback error stops delivery and attempts to interrupt the cell
// with a detached five-second budget, as on Timeout. Run returns a partial result
// with Process.ProcessID and unknown Reason alongside an SDK error preserving the
// local cause through errors.Is. Cleanup is best-effort: its failure does not
// replace the local error, and a successful interrupt does not confirm cell exit.
// Writers and callbacks run synchronously and must not block indefinitely.
// Any other failure after process creation (a transport or stream error) returns
// the partial result with Process.ProcessID and unknown Reason alongside the
// error, including without writers or callbacks; a run the sandbox ended before
// the code reached a kernel returns ProcessReasonFailed with ErrKernelUnavailable
// (see Sandbox.RunCode). An output stream that drops (a connection that fails
// or resets, a stream cut before its end, the client's own request timeout,
// HTTP 429 other than LIMIT_EXCEEDED, or a 5xx other than 501) is resumed from
// its last cursor, up to three times in a row without a new event; unlike Exec,
// a stream that goes quiet without closing is not resumed. Other
// failures do not retry the stream or trigger additional interruption; Timeout
// retains its documented interrupt semantics.
// Reconnect that process to wait, resume its logs, or interrupt it explicitly.
type RunCodeOptions struct {
	// Language selects the kernel language; empty defaults to python or Context's language.
	Language string
	// Context selects an existing context. It cannot be combined with ContextID or Isolated.
	Context *InterpreterContext
	// ContextID selects an existing context by ID and requires Language.
	ContextID string
	// Isolated creates a throwaway context and deletes it best-effort after execution.
	Isolated bool
	// Cwd is the working directory of the context the run creates: an Isolated
	// run's throwaway context, or the language's shared context when this
	// context-free run starts it (the language's first context-free run). A context's
	// directory is fixed when it is created: against one that already exists,
	// leave Cwd empty or name that context's directory; a different one returns
	// ErrUnsupportedOperation (400) and the code does not run. For another
	// directory, use Interpreter.CreateContext with CreateInterpreterContextOptions.Cwd.
	Cwd string
	// Env sets environment variables for implicit or isolated runs. Nil omits env;
	// an empty non-nil map sends {}. An explicit context takes its environment
	// at creation and rejects even an empty Env map. The language's shared
	// context keeps the environment of the run that started it: a later
	// context-free run with a different non-empty Env returns
	// ErrUnsupportedOperation (400) and the code does not run. The code can read
	// these variables: pass credentials for HTTPS APIs as project secrets
	// attached to the sandbox instead.
	Env map[string]string
	// Timeout bounds queueing, setup and execution; expiry interrupts the kernel.
	// Zero waits indefinitely while keeping the client's setup request timeout.
	// WaitForever, NoTimeout and durations above the timer maximum remove both bounds.
	// A run whose Timeout ends while it is queued in the SDK, behind another run
	// of this client in the same context, returns ProcessReasonTimedOut without
	// being submitted, and nothing is interrupted. The setup requests (creating
	// an Isolated run's throwaway context, then submitting the code) are bounded
	// by the Timeout left: one that outlives it returns ErrClientTimeout, and an
	// Isolated run whose context creation used up the Timeout returns
	// ErrRequestTimeout without running the code (both 408 REQUEST_TIMEOUT); the
	// throwaway context is deleted best-effort either way. When the Timeout ends
	// during the run, the SDK interrupts the kernel (like ^C) and waits up to
	// about 15 more seconds for the run to stop, so a run can take about 15
	// seconds longer than Timeout (up to about 25 when an older sandbox cannot
	// take the interrupt at once and the SDK keeps retrying it). A run already
	// submitted to the sandbox that has not reached its kernel yet (the kernel
	// is still starting, or the run waits in the sandbox behind a run from
	// another client) ends at once with ProcessReasonSignaled and does not run. A
	// TypeScript or JavaScript kernel that has not stopped the run 10 seconds
	// after the interrupt is killed by the sandbox: the run normally ends
	// ProcessReasonSignaled (it can still return ProcessReasonTimedOut when the
	// sandbox is slow to clean up the killed kernel), the kernel's state is
	// lost, and its context follows the rule for a kernel that stopped (see
	// Sandbox.RunCode).
	Timeout time.Duration
	// Stdout receives stdout frames as they arrive, while still retaining Logs.
	Stdout io.Writer
	// Stderr receives stderr frames as they arrive, while still retaining Logs.
	Stderr io.Writer
	// OnOutput receives rich outputs serially, each once its last log frame
	// has arrived (the sandbox splits a large one across frames); an error ends
	// delivery.
	OnOutput func(InterpreterOutput) error
	// OnError receives kernel exceptions serially; an error ends delivery.
	OnError func(InterpreterError) error
	// OnLog receives every frame serially, including setup and unknown channels.
	// Failures use the partial-result and cleanup semantics described on RunCodeOptions.
	OnLog func(LogFrame) error
}

// RunCode executes code through Interpreter.Run. Context-free runs share state
// per language. Explicit context loss returns ErrSessionNotFound without retry,
// and an explicit context whose kernel exited returns ErrSessionEnded (410)
// until it is deleted and created again.
//
// The first run of a language starts its kernel. In a Linux sandbox, GPU
// sandboxes included, that takes about two seconds and needs no network access:
// the platform provides ipykernel and Deno. Python code needs Python in the
// image. The platform's Deno needs glibc, so TypeScript and JavaScript on a
// musl-based image (such as Alpine) need a deno built for it on the image's
// PATH. A Python the platform's ipykernel does not cover installs ipykernel
// from PyPI (pypi.org, files.pythonhosted.org) on its first run, which a
// network policy must allow: any Python other than CPython 3.9 to 3.14 on glibc
// or 3.11 to 3.13 on musl, a free-threaded build, and a Python on an image with
// glibc older than 2.26. A macOS sandbox still installs the kernel, which takes
// a few seconds longer: Python installs ipykernel from PyPI unless the image's
// Python has it and its venv module, and TypeScript and JavaScript download
// Deno from dl.deno.land unless deno is on the image's PATH; under a network
// policy that blocks those hosts, allow them, or use an image whose Python has
// ipykernel and venv and that has deno on its PATH. When the sandbox ends the
// run before the code reaches a kernel (most often a kernel that could not be
// installed or started), RunCode returns ErrKernelUnavailable (source SDK)
// carrying the sandbox's setup diagnostic, alongside the partial result with
// ProcessReasonFailed. A run that waited behind another run in an explicit
// context that ended meanwhile (its kernel exited, or the context was deleted)
// returns ErrSessionEnded (410, source SDK) carrying the sandbox's diagnostic
// instead, with the same partial result. A kernel lost mid-run returns its
// partial output with ProcessReasonLost and a nil error; its state is gone.
// Context-free runs start a new kernel on the next run; an explicit context has
// ended, and every later run in it returns ErrSessionEnded until it is deleted
// and created again.
func (s *Sandbox) RunCode(ctx context.Context, code string, opts *RunCodeOptions) (*RunCodeResult, error) {
	return s.Interpreter().Run(ctx, code, opts)
}

// Run executes code and returns stdout, stderr, rich outputs and kernel errors.
// Timeout includes time queued behind another run in the same context. An
// expired queued run returns ProcessReasonTimedOut with an empty ProcessID.
// Callbacks must not synchronously run more code in the same context. A run the
// sandbox ended before the code reached a kernel returns ErrKernelUnavailable,
// or ErrSessionEnded when its context ended while it waited, with the partial
// result, as described on Sandbox.RunCode.
func (s *Interpreter) Run(ctx context.Context, code string, opts *RunCodeOptions) (*RunCodeResult, error) {
	options := RunCodeOptions{}
	if opts != nil {
		options = *opts
		options.Env = maps.Clone(opts.Env)
	}
	selection, err := s.selectContext(options)
	if err != nil {
		return nil, err
	}
	timeout, err := processTimeout("Timeout", options.Timeout)
	if err != nil {
		return nil, err
	}
	if err = s.sandbox.client.ensureOpen(); err != nil {
		return nil, err
	}
	budget := runCodeBudget{requestTimeout: options.Timeout}
	if timeout > 0 {
		budget.deadline = s.now().Add(timeout)
	}
	if options.Isolated {
		return s.runIsolated(ctx, code, runCodeExecution{options: options, selection: selection, budget: budget})
	}
	return s.runQueued(ctx, code, runCodeExecution{options: options, selection: selection, budget: budget})
}

type interpreterSelection struct {
	id       string
	language string
}

type runCodeBudget struct {
	requestTimeout time.Duration
	deadline       time.Time
}

func (b runCodeBudget) remaining(now time.Time) time.Duration {
	if b.deadline.IsZero() {
		return 0
	}
	return b.deadline.Sub(now)
}

func (b runCodeBudget) setupTimeout(now time.Time) time.Duration {
	if !b.deadline.IsZero() {
		return max(time.Nanosecond, b.remaining(now))
	}
	if b.requestTimeout != 0 {
		return NoTimeout
	}
	return 0
}

type runCodeExecution struct {
	options   RunCodeOptions
	selection interpreterSelection
	budget    runCodeBudget
}

func (s *Interpreter) selectContext(opts RunCodeOptions) (interpreterSelection, error) {
	if opts.Context != nil && opts.ContextID != "" {
		return interpreterSelection{}, badRequest("Context and ContextID cannot both be supplied")
	}
	explicit := opts.Context != nil || opts.ContextID != ""
	if opts.Isolated && explicit {
		return interpreterSelection{}, badRequest("Isolated cannot target an explicit interpreter context")
	}
	if explicit && opts.Env != nil {
		return interpreterSelection{}, badRequest("Env is only supported when creating a context or running implicitly")
	}
	if opts.Context != nil {
		return s.selectBoundContext(opts.Context, opts.Language)
	}
	if opts.ContextID != "" {
		bound, err := s.ConnectContext(opts.ContextID, opts.Language)
		if err != nil {
			return interpreterSelection{}, err
		}
		return interpreterSelection{id: bound.id, language: bound.language}, nil
	}
	language := opts.Language
	if language == "" {
		language = "python"
	}
	return interpreterSelection{language: language}, nil
}

func (s *Interpreter) selectBoundContext(
	bound *InterpreterContext, language string,
) (interpreterSelection, error) {
	if bound.service == nil {
		return interpreterSelection{}, badRequest("Context must be obtained from Interpreter")
	}
	rebound, err := s.ConnectContextJSON(bound.Identity())
	if err != nil {
		return interpreterSelection{}, err
	}
	if language != "" && language != rebound.language {
		return interpreterSelection{}, badRequest("Language does not match the context's language")
	}
	return interpreterSelection{id: rebound.id, language: rebound.language}, nil
}
