// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"
)

// ForkOptions selects the fork's name, memory copying, observation budget and retry key.
type ForkOptions struct {
	// Name is an optional non-blank name; empty uses the server's generated name.
	Name string
	// Memory selects whether to copy memory. Nil uses the platform default:
	// Linux copies memory unless stopped; Windows always copies memory; macOS
	// copies disk only.
	// Explicit true on macOS and explicit false on Windows are refused by the API.
	Memory *bool
	// Wait defaults to 60 seconds. NoWait performs only the POST; WaitForever
	// has no SDK deadline. Positive fractional durations are supported.
	Wait time.Duration
	// IdempotencyKey replays the same fork when the source and options match.
	// Empty generates a fresh key per call, even for named forks.
	IdempotencyKey string
}

// Fork copies this sandbox and returns the fork's last observed handle. Fork
// requires a persistent sandbox (CreateOptions.Persistent); others return
// ErrConflict. A running source waits for Started; a memory fork of a paused Linux
// or Windows source waits for Paused; all
// other forks wait for Stopped. Waiting forks refresh the source before POST.
// A waiting fork reads its source just before the POST. A source read while
// it moves (queued, creating or starting toward started, pausing toward
// paused, stopping toward stopped) counts as the state it moves to, since the
// API forks it from there; a source read as unknown, error, destroying or
// destroyed waits for the first of Started, Paused and Stopped.
// A Windows fork always copies memory, so its source must be running or paused:
// a stopped one returns ErrConflict. Memory false, or a fork the API does not
// support for the sandbox, returns ErrNotSupportedForClass, and a fork from an
// organization without Windows access ErrFeatureNotEnabled.
// NoWait skips every GET, including the source refresh. Accepted forks return
// their handle with a nil error when the wait times out, fails a read, or ends
// in a terminal state; check State() or Info(). If the server accepted the request,
// the returned *Sandbox is non-nil even when err is non-nil: delete it or keep it.
// Caller cancellation or deadline expiry remains reachable through errors.Is.
// If the POST itself is interrupted, reuse a caller-supplied IdempotencyKey
// with the same source and options to get the original fork. Reusing a key
// for a different fork returns ErrConflict. A fork that is no longer
// available returns ErrGone. Deleting the fork releases its key.
// The fork never inherits the source's toolbox override or access token.
// Sources with attached volumes currently return ErrConflict.
// A sandbox still starting, stopping or pausing is retried for up to 30 seconds on a
// transition-in-progress refusal, separately from Wait. Other conflicts and
// uncertain transport failures are not retried.
func (s *Sandbox) Fork(ctx context.Context, opts *ForkOptions) (*Sandbox, error) {
	if err := s.client.ensureOpen(); err != nil {
		return nil, err
	}
	options, err := prepareForkOptions(opts)
	if err != nil {
		return nil, err
	}
	budget := options.Wait
	// The preflight of every lifecycle call, before the source is read.
	segment, err := readableID(s.id)
	if err != nil {
		return nil, err
	}
	source, err := s.forkSource(ctx, budget)
	if err != nil {
		return nil, err
	}
	body := struct {
		Name   string `json:"name,omitempty"`
		Memory *bool  `json:"memory,omitempty"`
	}{options.Name, clonePointer(options.Memory)}
	key := options.IdempotencyKey
	if key == "" {
		key = randomIdempotencyKey()
	}
	var raw JSONValue
	retried, err := s.client.retrySandboxTransition(ctx, apiRequest{
		Method: http.MethodPost, Path: "/sandboxes/" + segment + "/fork", Body: body, Result: &raw,
		IdempotencyKey: key,
	})
	if err != nil {
		return nil, err
	}
	fork, err := s.parseFork(raw, source)
	if err != nil {
		return nil, err
	}
	if err = acceptedWaitError(ctx, nil); err != nil {
		return fork, err
	}
	if budget == NoWait {
		return fork, nil
	}
	wait := forkWait{targets: forkWaitTargets(source, options.Memory), budget: budget, memory: options.Memory}
	if retried {
		wait.refreshSource = s
	}
	return fork.observeFork(ctx, wait)
}

// forkWaitTargets returns the states a fork's wait ends on, from its source's
// last read state. The API forks a source that is started, paused or stopped,
// and one still moving toward them from the state it moves to, so a read taken
// during that move (or one that lags it) names the state the fork follows. A
// fork of a running source lands resting and is then started; a memory fork of
// a paused Linux or Windows source rests paused; every other fork rests stopped. A source
// state that names none of them waits for the first resting state the fork
// reaches.
func forkWaitTargets(source SandboxInfo, memory *bool) []SandboxState {
	switch source.State {
	case SandboxStateStarted, SandboxStateQueued, SandboxStateCreating, SandboxStateStarting:
		return []SandboxState{SandboxStateStarted}
	case SandboxStatePaused, SandboxStatePausing:
		if (source.Class == SandboxClassLinux || source.Class == SandboxClassWindows) && (memory == nil || *memory) {
			return []SandboxState{SandboxStatePaused}
		}
		return []SandboxState{SandboxStateStopped}
	case SandboxStateStopped, SandboxStateStopping:
		return []SandboxState{SandboxStateStopped}
	case SandboxStateDestroying, SandboxStateDestroyed, SandboxStateError, SandboxStateUnknown:
		return []SandboxState{SandboxStateStarted, SandboxStatePaused, SandboxStateStopped}
	default:
		return []SandboxState{SandboxStateStarted, SandboxStatePaused, SandboxStateStopped}
	}
}

func prepareForkOptions(opts *ForkOptions) (ForkOptions, error) {
	options := ForkOptions{}
	if opts != nil {
		options = *opts
	}
	budget, err := lifecycleWaitBudget(options.Wait)
	if err != nil {
		return options, err
	}
	options.Wait = budget
	if options.Name != "" && (createTrim(options.Name) == "" || !utf8.ValidString(options.Name)) {
		return options, badRequest("fork name must be non-blank valid UTF-8 when given")
	}
	if options.IdempotencyKey != "" {
		if keyErr := idempotencyKeyText(options.IdempotencyKey); keyErr != nil {
			return options, keyErr
		}
	}
	return options, nil
}

func (s *Sandbox) forkSource(ctx context.Context, budget time.Duration) (SandboxInfo, error) {
	source := s.Info()
	if budget == NoWait {
		return source, nil
	}
	if source.Class == SandboxClassGPU || (source.Class == SandboxClassUnknown && source.RawClass != "") {
		return source, newSDKError(CodeUnsupportedOperation, 400, "unsupported sandbox class "+source.RawClass)
	}
	if err := s.Refresh(ctx); err != nil {
		return source, err
	}
	source = s.Info()
	switch source.Class {
	case SandboxClassLinux, SandboxClassMacOS, SandboxClassWindows:
		return source, nil
	case SandboxClassGPU, SandboxClassUnknown:
		return source, newSDKError(CodeUnsupportedOperation, 400, "unsupported sandbox class "+source.RawClass)
	default:
		return source, newSDKError(CodeUnsupportedOperation, 400, "unsupported sandbox class "+source.RawClass)
	}
}

func (s *Sandbox) parseFork(raw JSONValue, source SandboxInfo) (*Sandbox, error) {
	object, err := parseObject(raw, "sandbox fork")
	if err != nil {
		return nil, err
	}
	id, err := field[string](object, "id", true)
	if err != nil {
		return nil, err
	}
	if pathErr := checkResponseID(id); pathErr != nil {
		return nil, badRequest("sandbox fork response is missing the sandbox id")
	}
	status, from := createResponseText(object, "status"), createResponseText(object, "forked_from")
	if from == "" {
		from = s.id
	}
	return s.client.newSandbox(sandboxInit{
		Info: SandboxInfo{
			ID: id, State: sandboxState(status), RawState: status,
			Class: source.Class, RawClass: source.RawClass, ForkedFrom: from, Region: regionOf(id),
			Persistent: clonePointer(source.Persistent),
		},
		ToolboxURL: createResponseToolboxURL(object, id),
	})
}

type forkWait struct {
	targets       []SandboxState
	budget        time.Duration
	memory        *bool
	refreshSource *Sandbox
}

func (s *Sandbox) observeFork(ctx context.Context, wait forkWait) (*Sandbox, error) {
	started := time.Now()
	targets, budget := wait.targets, wait.budget
	readCtx := ctx
	if budget != WaitForever {
		var cancel context.CancelFunc
		readCtx, cancel = context.WithTimeout(ctx, budget)
		defer cancel()
	}
	if wait.refreshSource != nil {
		// A refusal invalidates the source observation used to choose the wait.
		// Refresh it within the same budget as the fork's remaining observations.
		if err := wait.refreshSource.Refresh(readCtx); err != nil {
			return s, acceptedWaitError(ctx, err)
		}
		targets = forkWaitTargets(wait.refreshSource.Info(), wait.memory)
	}
	s.mu.RLock()
	toolbox := s.toolboxURL
	s.mu.RUnlock()
	if err := s.Refresh(readCtx); err != nil {
		return s, acceptedWaitError(ctx, err)
	}
	if toolbox != "" {
		// Match Sandbox.ts fork: prefer the fork POST's toolbox destination on
		// this initial detail refresh; never inherit the source's override.
		s.mu.Lock()
		s.toolboxURL = toolbox
		s.mu.Unlock()
	}
	remaining := budget
	if budget != WaitForever {
		remaining -= time.Since(started)
	}
	if !slices.Contains(targets, s.State()) && (remaining > 0 || budget == WaitForever) {
		err := s.wait(ctx, &WaitOptions{Until: targets, Timeout: remaining}, true)
		return s, acceptedWaitError(ctx, err)
	}
	return s, acceptedWaitError(ctx, nil)
}
