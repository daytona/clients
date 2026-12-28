// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package workload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/wait"
)

type SandboxWaitOptions struct {
	ID                  string
	Target              string
	Timeout             time.Duration
	AllowInitialStopped bool
	// A macOS pause the Mac cannot finish puts the sandbox back to running. The pause POST commits
	// pausing before it answers, and the API holds `?wait=paused` through pausing, so any running
	// answer after the POST is that failed pause: a conflict, as in the SDKs' macOS pause.
	RunningAgainFails bool
	// A macOS fork of a running source rests stopped until its disk is ready,
	// then starts: a wait for running must continue past stopping/stopped.
	StoppedPassed bool
	// A restart begins and ends running: a running answer counts only after the
	// sandbox was seen leaving running, and the stop before its start (stopping,
	// stopped) is expected. Once the start has begun, stopped or paused is its
	// failure.
	Restart bool
	// Create marks the wait of a create or fork: a failed sandbox whose error
	// names a create timeout is reported as that timeout.
	Create bool
	// Fork marks a create wait that is a fork's, whose retry forks anew
	// unless it passes the same --idempotency-key (no key derives from
	// --name, as a create's does).
	Fork bool
	// Wake is the acceptance of a start, resume or restart that carried a
	// version; nil (an older server) keeps the wait rules above.
	Wake *Wake
	// Lookup is the read that found the sandbox just before the wait, when
	// one did (`sandbox wait`): a wait for running judges its queue fields
	// as the first observation, so a pending resume is held short from the
	// first read and a queue timeout ends the wait at once.
	Lookup *gen.Sandbox
}

// Wake is what the wait reads from a start, resume or restart's 202.
type Wake struct {
	// Operation is start, resume or restart.
	Operation string
	// Fence is the sandbox's version at acceptance: observations with a lower
	// version were read before the wake and are ignored.
	Fence int64
	// TimeoutAt is when the pending wake times out in the queue; zero when
	// the answer did not say.
	TimeoutAt time.Time
}

// ErrCreateTimedOut marks a create or fork that ended failed because its
// create timeout passed (queue_timed_out or boot_timed_out).
var ErrCreateTimedOut = errors.New("create timed out")

// ErrWakeTimedOut marks a start, resume or restart that the server ended
// because it found no capacity before the wake's queue timeout.
var ErrWakeTimedOut = errors.New("wake timed out in the queue")

// ErrImageQueueTimedOut marks an image whose build never got a builder before
// its create timeout.
var ErrImageQueueTimedOut = errors.New("image build timed out in the queue")

// ParseWake reads the version fence from a wake's 202 body. A body without a
// positive integer version (a server from before the fence; version 0 counts
// as none, as in the SDKs) gives nil; malformed optional fields are ignored,
// never an error.
func ParseWake(operation string, body []byte) *Wake {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return nil
	}
	var version *int64
	if json.Unmarshal(fields["version"], &version) != nil || version == nil || *version <= 0 {
		return nil
	}
	wake := &Wake{Operation: operation, Fence: *version}
	var timeoutAt *time.Time
	if json.Unmarshal(fields["start_timeout_at"], &timeoutAt) == nil && timeoutAt != nil {
		wake.TimeoutAt = *timeoutAt
	}
	return wake
}

// PendingPollIntervals space the reads while a start or resume waits in the
// queue, which can take far longer than a boot: a second, then two.
var PendingPollIntervals = []time.Duration{time.Second, 2 * time.Second}

// WakePending reports whether the start or resume may still be waiting: the
// last read says so, or no read at or after the fence has said otherwise.
func WakePending(detail gen.Sandbox, wake *Wake) bool {
	if detail.StartPending != nil && *detail.StartPending {
		return true
	}
	return wake != nil && (detail.Version == nil || *detail.Version < wake.Fence)
}

// transientReadBackoff paces the reads sent again after a transient failure
// the server gave no retry hint for: 1 s doubling to 10 s.
func transientReadBackoff(failures int) time.Duration {
	return min(time.Second<<min(failures-1, 4), 10*time.Second)
}

// RetryRead runs read, a read-only lookup, again after each transient failure
// (api.TransientRead), paced as a wait's reads are, until it succeeds, fails
// otherwise, or the next attempt would start after deadline. A run that ends
// on the deadline after a transient failure is the timeout of a wait of
// timeout carrying that failure (wait.ReadTimeoutError), as a wait's reads
// end; only a server retry hint longer than the time left returns the
// failure itself. It returns the time it paused between attempts and the
// error, or, when ctx ended, the interruption or timeout it ended with
// (cerr.FromContext).
func RetryRead(ctx context.Context, deadline time.Time, timeout time.Duration, read func(context.Context) error) (time.Duration, error) {
	var paused time.Duration
	for failures := 1; ; failures++ {
		err := read(ctx)
		if err == nil {
			return paused, nil
		}
		if ctxErr := cerr.FromContext(ctx); ctxErr != nil {
			return paused, ctxErr
		}
		delay, transient := api.TransientRead(err, transientReadBackoff(failures))
		if !transient {
			return paused, err
		}
		remaining := time.Until(deadline)
		if hint, ok := api.RetryHint(err); ok && remaining > 0 && hint >= remaining {
			return paused, err
		}
		if remaining <= delay {
			return paused, wait.ReadTimeoutError(timeout, err)
		}
		began := time.Now()
		woke := readRetryPause(ctx, delay)
		paused += time.Since(began)
		if !woke {
			return paused, cerr.FromContext(ctx)
		}
		// A timer may wake late: no attempt starts after the deadline.
		if !time.Now().Before(deadline) {
			return paused, wait.ReadTimeoutError(timeout, err)
		}
	}
}

// readRetryPause waits d for RetryRead, and reports false when ctx ends
// first. Tests replace it to wake late.
var readRetryPause = func(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// wakeObserved applies the wake rule to one fenced observation. handled is
// false when the observation does not settle anything the rule decides, and
// the operation's own rules apply.
func wakeObserved(options SandboxWaitOptions, detail gen.Sandbox) (done bool, err error, handled bool) {
	wake := options.Wake
	if detail.Version != nil && *detail.Version < wake.Fence {
		return false, nil, true
	}
	pending := detail.StartPending
	switch detail.Status {
	case "running":
		if detail.Version == nil {
			return false, nil, false
		}
		// The restart's 202 wrote stopping at the fence, so running past it
		// is the restarted sandbox; running at the fence is the one it
		// began in, and restartObserved waits for it to leave.
		if options.Restart && *detail.Version == wake.Fence {
			return false, nil, false
		}
		// Running is the start, whatever start_pending says.
		return true, nil, true
	case "stopped", "paused":
		if pending == nil {
			return false, nil, false
		}
		if *pending {
			return false, nil, true
		}
		if detail.LastError != nil && *detail.LastError == gen.QUEUETIMEOUT {
			return false, wakeTimedOut(wake.Operation, options.ID, detail.Status), true
		}
		if detail.Error != nil && *detail.Error != "" {
			return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running: %s", options.ID, detail.Status, *detail.Error), true
		}
		return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running", options.ID, detail.Status), true
	}
	return false, nil, false
}

// wakeTimedOut is the exit-8 error of a start, resume or restart the server
// ended because no capacity freed up before its queue timeout.
func wakeTimedOut(operation, id, status string) error {
	hint := fmt.Sprintf("the sandbox kept its data; start it again later with `daytona sandbox start %s`", id)
	if operation == "resume" {
		hint = fmt.Sprintf("the sandbox kept its memory and data; resume it again later with `daytona sandbox resume %s` (a start would discard the memory)", id)
	}
	if operation != "restart" {
		hint += ", or pass a longer --queue-timeout"
	}
	return cerr.Wrap(cerr.ExitTimeout, ErrWakeTimedOut, "%s of sandbox %s timed out in the queue; the sandbox is %s", operation, id, status).
		WithHint("%s", hint)
}

// queuedWakeObserved applies the queue's fields to a wait for running that
// no wake of this command fenced (`sandbox wait`, or a wake an older server
// accepted without a version): a stopped or paused sandbox whose start or
// resume is still pending in the queue is waited for, as is a stopping one
// whose start is pending (a restart's stop), and one whose wake the queue
// timed out ends with exit code 8. handled is false for anything else,
// which the wait's own rules judge.
func queuedWakeObserved(options SandboxWaitOptions, detail gen.Sandbox) (done bool, err error, handled bool) {
	if options.Wake != nil || options.Target != "running" {
		return false, nil, false
	}
	switch detail.Status {
	case "stopped", "paused", "stopping":
	default:
		return false, nil, false
	}
	if detail.StartPending != nil && *detail.StartPending {
		return false, nil, true
	}
	if detail.Status == "stopping" {
		return false, nil, false
	}
	if detail.LastError != nil && *detail.LastError == gen.QUEUETIMEOUT {
		operation := "start"
		if detail.Status == "paused" {
			operation = "resume"
		}
		return false, wakeTimedOut(operation, options.ID, detail.Status), true
	}
	return false, nil, false
}

// createFailure reports a create or fork that ended failed on its create
// timeout; nil for any other failure.
func createFailure(options SandboxWaitOptions, detail gen.Sandbox) error {
	if !options.Create || detail.Status != "failed" || detail.Error == nil {
		return nil
	}
	switch *detail.Error {
	case "queue_timed_out":
		failure := cerr.Wrap(cerr.ExitTimeout, ErrCreateTimedOut, "create timed out in the queue (queue_timed_out); retry, or pass a longer --create-timeout")
		if options.Fork {
			return failure.WithHint("the failed fork stays readable with `daytona sandbox get %s`; delete it with `daytona sandbox delete %s`. A retry forks anew, unless it passes the same --idempotency-key within an hour, which returns this fork again", options.ID, options.ID)
		}
		return failure.WithHint("the failed sandbox stays readable with `daytona sandbox get %s`; a retry with the same --name or --idempotency-key within an hour returns it again, so delete it first (`daytona sandbox delete %s`) or pass a new --idempotency-key", options.ID, options.ID)
	case "boot_timed_out":
		return cerr.Wrap(cerr.ExitConflict, ErrCreateTimedOut, "sandbox did not finish booting before its create timeout (boot_timed_out)").
			WithHint("check it with `daytona sandbox get %s`; delete it with `daytona sandbox delete %s`", options.ID, options.ID)
	}
	return nil
}

func ParseTimeout(raw string) (time.Duration, error) {
	timeout, err := time.ParseDuration(raw)
	if err != nil {
		return 0, cerr.Usage("invalid --timeout %q: %v", raw, err)
	}
	if timeout <= 0 {
		return 0, cerr.Usage("--timeout must be greater than zero")
	}
	return timeout, nil
}

func WaitForSandbox(ctx context.Context, client *api.Client, options SandboxWaitOptions) (api.Raw[gen.Sandbox], error) {
	// The API answers a wait for anything but a sandbox status with 400.
	if !gen.SandboxStatus(options.Target).Valid() {
		return api.Raw[gen.Sandbox]{}, cerr.Usage("cannot wait for %q: not a sandbox status", options.Target)
	}
	queryKey := "wait"
	if options.Target == "stopped" || options.Target == "deleted" {
		queryKey = "wait_exact"
	}
	// A wait-for-running that OBSERVES the sandbox drop into stopping/stopped
	// has lost its race and should say so — but the first observation may
	// legitimately be the state we are leaving: `start` on a stopped sandbox
	// long-polls `?wait=running`, and the server answers at once with the
	// still-`stopped` status before the transition becomes visible. So a settled
	// state counts as a conflict only after the sandbox was seen somewhere
	// else first.
	var seenProgress bool
	// For a restart: whether the sandbox was seen leaving running, and whether
	// its start was seen beginning.
	var leftRunning, restartStarting bool
	interval := 200 * time.Millisecond
	if options.StoppedPassed {
		// Disk preparation can return stopped immediately instead of long-polling.
		interval = time.Second
	}
	// While a fenced start or resume waits in the queue (a day by default),
	// reads come every second or two, counted from when each was sent: the
	// server answers a read at stopped at once.
	var readStarted time.Time
	var readRemaining time.Duration
	var heldLast bool
	// A resume waits with short holds: a fenced one from the start, and a
	// wait for running once a read shows one pending (paused with
	// start_pending).
	resumePending := false
	notePendingResume := func(detail gen.Sandbox) {
		if options.Target == "running" && detail.Status == "paused" && detail.StartPending != nil && *detail.StartPending {
			resumePending = true
		}
	}
	if options.Lookup != nil {
		if _, err, handled := queuedWakeObserved(options, *options.Lookup); handled && err != nil {
			return api.Raw[gen.Sandbox]{}, err
		}
		notePendingResume(*options.Lookup)
	}
	resuming := func() bool {
		return resumePending || (options.Wake != nil && options.Wake.Operation == "resume")
	}
	pendingReads := 0
	pace := func(raw api.Raw[gen.Sandbox]) time.Duration {
		if !WakePending(raw.V, options.Wake) {
			return interval
		}
		cadence := PendingPollIntervals[min(pendingReads, len(PendingPollIntervals)-1)]
		pendingReads++
		return max(interval, cadence-time.Since(readStarted))
	}
	pacing := wait.Pacing[api.Raw[gen.Sandbox]]{
		Next: func(raw api.Raw[gen.Sandbox], _ int) time.Duration {
			pause := pace(raw)
			if resuming() {
				pause = ResumePause(pause, readRemaining-time.Since(readStarted), heldLast)
			}
			return pause
		},
		// A rate limit, a 503 or a lost connection does not end the wait:
		// the read is sent again within --timeout.
		Transient: func(err error, failures int) (time.Duration, bool) {
			return api.TransientRead(err, transientReadBackoff(failures))
		},
		Hint: api.RetryHint,
	}
	var requestErr error
	final, err := wait.UntilPaced(ctx, options.Timeout, pacing,
		func(ctx context.Context, remaining time.Duration) (api.Raw[gen.Sandbox], error) {
			readStarted, readRemaining = time.Now(), remaining
			var detail api.Raw[gen.Sandbox]
			query := url.Values{
				queryKey:     {options.Target},
				"timeout_ms": {strconv.FormatInt(longPollMillis(remaining), 10)},
			}
			if options.Restart && !leftRunning && options.Wake == nil {
				// A long poll for running would answer with the running the
				// restart begins in; with a fence that answer is ignored.
				query = nil
			}
			if resuming() && query != nil {
				// The server does not release a wait for running when a
				// resume settles back to paused, so holds stay short and the
				// last read inside the budget is not held at all.
				hold := min(resumeHold, remaining-resumeReserve)
				query.Set("timeout_ms", strconv.FormatInt(longPollMillis(hold), 10))
				if hold <= 0 {
					query = nil
				}
			}
			heldLast = query != nil
			err := client.Do(ctx, http.MethodGet, fmt.Sprintf("/sandboxes/%s", url.PathEscape(options.ID)), query, nil, &detail)
			requestErr = err
			return detail, err
		},
		func(raw api.Raw[gen.Sandbox]) (bool, error) {
			detail := raw.V
			notePendingResume(detail)
			if options.Restart && options.Wake != nil && detail.Status != "running" &&
				detail.Version != nil && *detail.Version >= options.Wake.Fence {
				// The wake rule may settle this read itself (a stop waiting
				// for its start in the queue): the restart has left running.
				leftRunning = true
			}
			if options.Wake != nil {
				if done, err, handled := wakeObserved(options, detail); handled {
					return done, err
				}
			}
			if options.Restart {
				return restartObserved(options, detail, &leftRunning, &restartStarting)
			}
			if done, err, handled := queuedWakeObserved(options, detail); handled {
				return done, err
			}
			if detail.Status == options.Target {
				return true, nil
			}
			if err := createFailure(options, detail); err != nil {
				return false, err
			}
			if detail.Status == "running" && options.RunningAgainFails {
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			}
			switch detail.Status {
			case "failed", "lost":
				if detail.Error != nil && *detail.Error != "" {
					return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s: %s", options.ID, detail.Status, options.Target, *detail.Error)
				}
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			case "deleted":
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			case "deleting":
				if options.Target == "deleted" {
					return false, nil
				}
				return false, cerr.New(cerr.ExitConflict, "sandbox %s is being deleted, will not reach %s", options.ID, options.Target)
			case "stopping", "stopped":
				if options.Target != "running" {
					return false, nil
				}
				if options.StoppedPassed {
					return false, nil
				}
				// A start's first reads can still show the sandbox resting or,
				// for a paused macOS cold start, its stop before the boot.
				if options.AllowInitialStopped && !seenProgress {
					return false, nil
				}
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			case "paused":
				if !options.AllowInitialStopped {
					seenProgress = true
					return false, nil
				}
				if !seenProgress {
					return false, nil
				}
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not %s", options.ID, detail.Status, options.Target)
			default:
				seenProgress = true
				return false, nil
			}
		},
		nil,
	)
	if options.Wake != nil && cerr.ExitCode(err) == cerr.ExitTimeout && ctx.Err() == nil && !errors.Is(err, requestErr) && !errors.Is(err, ErrWakeTimedOut) {
		hint := fmt.Sprintf("the server keeps the %s; check it with `daytona sandbox get %s`", options.Wake.Operation, options.ID)
		if !options.Wake.TimeoutAt.IsZero() {
			hint += fmt.Sprintf("; it times out in the queue at %s", options.Wake.TimeoutAt.UTC().Format(time.RFC3339))
		}
		return final, cerr.Wrap(cerr.ExitTimeout, err, "sandbox %s is still waiting to start; it will start when capacity frees up, or run 'daytona sandbox stop %s' to cancel", options.ID, options.ID).
			WithHint("%s", hint)
	}
	return final, err
}

// restartObserved decides a restart's wait on one read of the sandbox.
func restartObserved(options SandboxWaitOptions, detail gen.Sandbox, leftRunning, starting *bool) (bool, error) {
	switch detail.Status {
	case "running":
		return *leftRunning, nil
	case "stopping":
		*leftRunning = true
		return false, nil
	case "stopped":
		*leftRunning = true
		if *starting {
			if detail.Error != nil && *detail.Error != "" {
				return false, cerr.New(cerr.ExitConflict, "sandbox %s reached stopped, not running: %s", options.ID, *detail.Error)
			}
			return false, cerr.New(cerr.ExitConflict, "sandbox %s reached stopped, not running", options.ID)
		}
		return false, nil
	case "queued", "pending", "assigned", "booting":
		*leftRunning, *starting = true, true
		return false, nil
	case "paused":
		if *starting {
			return false, cerr.New(cerr.ExitConflict, "sandbox %s reached paused, not running", options.ID)
		}
		return false, nil
	case "failed", "lost":
		if detail.Error != nil && *detail.Error != "" {
			return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running: %s", options.ID, detail.Status, *detail.Error)
		}
		return false, cerr.New(cerr.ExitConflict, "sandbox %s reached %s, not running", options.ID, detail.Status)
	case "deleted":
		return false, cerr.New(cerr.ExitConflict, "sandbox %s reached deleted, not running", options.ID)
	case "deleting":
		return false, cerr.New(cerr.ExitConflict, "sandbox %s is being deleted, will not reach running", options.ID)
	default:
		return false, nil
	}
}

func WaitForImage(ctx context.Context, client *api.Client, id string, timeout time.Duration) (api.Raw[gen.Image], error) {
	var requestErr error
	image, err := wait.Until(ctx, timeout, 200*time.Millisecond,
		func(ctx context.Context, remaining time.Duration) (api.Raw[gen.Image], error) {
			var image api.Raw[gen.Image]
			query := url.Values{
				"wait":       {"ready"},
				"timeout_ms": {strconv.FormatInt(longPollMillis(remaining), 10)},
			}
			err := client.Do(ctx, http.MethodGet, fmt.Sprintf("/images/%s", url.PathEscape(id)), query, nil, &image)
			requestErr = err
			return image, err
		},
		func(image api.Raw[gen.Image]) (bool, error) {
			// queued (waiting for a builder slot), pending and building keep waiting.
			if image.V.Status == "ready" {
				return true, nil
			}
			if image.V.Status == "failed" && image.V.Error != nil && *image.V.Error == "queue_timed_out" {
				return false, cerr.Wrap(cerr.ExitTimeout, ErrImageQueueTimedOut, "image build timed out waiting for a builder (queue_timed_out)").
					WithHint("image %s failed; create it again later, or pass a longer --create-timeout to `daytona image create` or `daytona image build`", id)
			}
			if image.V.Status == "failed" || image.V.Status == "error" {
				message := fmt.Sprintf("image %s reached %s, not ready", id, image.V.Status)
				if image.V.Error != nil && *image.V.Error != "" {
					message += ": " + *image.V.Error
				}
				// Older contracts have no typed error_code; retain it when a
				// newer server records one without changing the exit code.
				var detail struct {
					ErrorCode string `json:"error_code"`
				}
				if json.Unmarshal(image.JSON, &detail) == nil && detail.ErrorCode != "" {
					message += " (" + detail.ErrorCode + ")"
				}
				return false, cerr.New(cerr.ExitFailure, "%s", message)
			}
			return false, nil
		},
		nil,
	)
	if cerr.ExitCode(err) == cerr.ExitTimeout && ctx.Err() == nil && !errors.Is(err, requestErr) && !errors.Is(err, ErrImageQueueTimedOut) {
		return image, cerr.Wrap(cerr.ExitTimeout, err, "timed out after %s waiting for image %s to become ready; check it with daytona image get %s", timeout, id, id).
			WithHint("%s", cerr.DetailsOf(err).Hint)
	}
	return image, err
}

func WaitForSnapshot(ctx context.Context, client *api.Client, id string, timeout time.Duration) (api.Raw[gen.Snapshot], error) {
	var requestErr error
	snapshot, err := wait.Until(ctx, timeout, 200*time.Millisecond,
		func(ctx context.Context, remaining time.Duration) (api.Raw[gen.Snapshot], error) {
			var snapshot api.Raw[gen.Snapshot]
			query := url.Values{
				"wait":       {"ready"},
				"timeout_ms": {strconv.FormatInt(longPollMillis(remaining), 10)},
			}
			err := client.Do(ctx, http.MethodGet, fmt.Sprintf("/snapshots/%s", url.PathEscape(id)), query, nil, &snapshot)
			requestErr = err
			return snapshot, err
		},
		func(snapshot api.Raw[gen.Snapshot]) (bool, error) {
			if snapshot.V.Status == "ready" {
				return true, nil
			}
			if snapshot.V.Status == "failed" {
				if snapshot.V.Error != nil && *snapshot.V.Error != "" {
					return false, cerr.New(cerr.ExitFailure, "snapshot %s reached failed, not ready: %s", id, *snapshot.V.Error)
				}
				return false, cerr.New(cerr.ExitFailure, "snapshot %s reached failed, not ready", id)
			}
			return false, nil
		},
		nil,
	)
	if cerr.ExitCode(err) == cerr.ExitTimeout && ctx.Err() == nil && !errors.Is(err, requestErr) {
		return snapshot, cerr.Wrap(cerr.ExitTimeout, err, "timed out after %s waiting for snapshot %s to become ready; check it with daytona snapshot get %s", timeout, id, id).
			WithHint("%s", cerr.DetailsOf(err).Hint)
	}
	return snapshot, err
}

// resumeHold caps each held read of a resume; resumeReserve is the
// end of the budget kept for the final unheld read.
const (
	resumeHold    = 5 * time.Second
	resumeReserve = time.Second
)

// ResumePause is the pause before a resume's next read, given the
// paced one, the budget left, and whether the last read was held: it never
// sleeps into the reserve kept for the final unheld read, and a held read
// that ends inside the reserve is followed at once by the unheld one.
func ResumePause(pause, remaining time.Duration, heldLast bool) time.Duration {
	if room := remaining - resumeReserve; room > 0 {
		return min(pause, room)
	}
	if heldLast {
		return 0
	}
	return pause
}

func longPollMillis(timeout time.Duration) int64 {
	chunk := timeout
	if chunk > 55*time.Second {
		chunk = 55 * time.Second
	}
	if chunk < 0 {
		chunk = 0
	}
	if chunk == 0 {
		return 0
	}
	return int64((chunk + time.Millisecond - 1) / time.Millisecond)
}
