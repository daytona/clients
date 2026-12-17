// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// restartInPlaceStatus is the status a restart is accepted with when the
// sandbox reboots in place (a GPU sandbox that runs in a virtual machine): it
// stays started through the reboot, and its toolbox answers again once the
// rebooted guest is up.
const restartInPlaceStatus = "running"

// The toolbox probes of an in-place restart: each bounded by
// restartProbeTimeout (and the wait's deadline), and started no sooner than
// restartProbeInterval after the one before.
const (
	restartProbeTimeout  = 10 * time.Second
	restartProbeInterval = 500 * time.Millisecond
)

// restartStatus is the sandbox's status at the restart's acceptance, the one
// field of the answer the SDK reads.
func restartStatus(raw json.RawMessage) (string, error) {
	object, err := parseObject(raw, "restart")
	if err != nil {
		return "", err
	}
	status, err := field[string](object, "status", true)
	if err != nil {
		return "", badRequest("restart response is missing its status")
	}
	return status, nil
}

// awaitRebootedToolbox is the wait of a restart in place: until the toolbox
// answers GET /version (the API answered the restart once the old guest went
// down, so the next answer is the rebooted guest's).
func (s *Sandbox) awaitRebootedToolbox(ctx context.Context, w *sandboxWait) error {
	s.mu.RLock()
	known := s.toolboxURL != ""
	s.mu.RUnlock()
	if !known {
		if err := s.refreshWithin(ctx, w); err != nil {
			return err
		}
	}
	var retry readBackoff
	for {
		if err := w.ended(ctx); err != nil {
			return err
		}
		probeStarted := time.Now()
		timeout := restartProbeTimeout
		if !w.deadline.IsZero() {
			// The probe ends by the deadline, so an answer never arrives after
			// it; a spent budget sends none (zero would mean the client's
			// request timeout).
			left := w.deadline.Sub(probeStarted)
			if left <= 0 {
				return w.probeExpired(ctx, retry.lastErr)
			}
			timeout = min(timeout, left)
		}
		err := s.toolbox().do(ctx, toolboxRequest{Method: http.MethodGet, Path: "/version", Timeout: timeout})
		if err == nil {
			return nil
		}
		if final := s.probeFailed(ctx, w, err); final != nil {
			return final
		}
		pause, retryable := retry.next(ctx, err)
		if !retryable {
			return err
		}
		// Never sooner than the probe spacing, whatever the backoff.
		pause = max(pause, restartProbeInterval-time.Since(probeStarted))
		if !w.deadline.IsZero() {
			pause = min(pause, time.Until(w.deadline))
		}
		if err = s.pauseWithin(ctx, pause); err != nil {
			return err
		}
	}
}

// probeFailed decides a failed probe that ends the wait: a toolbox that
// answers that the sandbox is not running, or that it failed to start (the
// answer after a reboot that failed): one read of the sandbox decides between
// a reboot that failed and the toolbox's own error; and a probe the wait's
// deadline cut. Nil leaves the failure to the retry policy.
func (s *Sandbox) probeFailed(ctx context.Context, w *sandboxWait, err error) error {
	if errors.Is(err, ErrSandboxNotRunning) || errors.Is(err, ErrSandboxStartFailed) {
		if refreshErr := s.refreshWithin(ctx, w); refreshErr != nil {
			return refreshErr
		}
		if info := s.Info(); info.State != SandboxStateStarted {
			return w.terminalError(stateObservation{State: info.State, RawState: info.RawState, Reason: info.Error})
		}
		return err
	}
	spent := !w.deadline.IsZero() && !time.Now().Before(w.deadline)
	if ctx.Err() == nil && errors.Is(err, ErrClientTimeout) && spent {
		return w.probeExpired(ctx, err)
	}
	return nil
}

// refreshWithin reads the sandbox once, bounded by the wait's deadline.
func (s *Sandbox) refreshWithin(ctx context.Context, w *sandboxWait) error {
	readCtx := ctx
	if !w.deadline.IsZero() {
		var cancel context.CancelFunc
		readCtx, cancel = context.WithDeadline(ctx, w.deadline)
		defer cancel()
	}
	err := s.Refresh(readCtx)
	if err != nil && ctx.Err() == nil && readCtx.Err() != nil {
		return w.probeExpired(ctx, err)
	}
	return err
}

// probeExpired is the error of an in-place restart whose deadline passed:
// the caller's context.DeadlineExceeded when the deadline is the context's,
// else the SDK's wait timeout wrapping the last failure.
func (w *sandboxWait) probeExpired(ctx context.Context, cause error) error {
	if w.contextDeadline {
		return transportError(ctx, context.DeadlineExceeded)
	}
	return waitTimeout(cause)
}

// pauseWithin sleeps, interrupted by the caller and Client.Close.
func (s *Sandbox) pauseWithin(ctx context.Context, pause time.Duration) error {
	timer := time.NewTimer(max(0, pause))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return transportError(ctx, ctx.Err())
	case <-s.client.ctx.Done():
		return closedError()
	case <-timer.C:
		return nil
	}
}
