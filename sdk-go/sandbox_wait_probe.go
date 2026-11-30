// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"time"

	"go.daytona.com/sdk/v2/internal/events"
)

type sandboxWatch struct {
	events   <-chan stateObservation
	activity events.WatchLiveness
}

type waitProbe struct {
	watch      sandboxWatch
	before     events.FrameStamp
	delay      time.Duration
	shortFirst bool
	retry      *waitReadRetry
}

func newWaitProbe(watch sandboxWatch, deadline time.Time, retry *waitReadRetry) waitProbe {
	delay := waitEarlyProbe
	if remaining := waitRemaining(deadline); remaining >= 0 {
		delay = min(delay, remaining/2)
	}
	return waitProbe{
		watch: watch, delay: watch.activity.Jitter(delay), shortFirst: delay < waitEarlyProbe, retry: retry,
	}
}

func (p *waitProbe) ready() bool {
	frame := p.watch.activity.Frame()
	p.before = frame
	quiet := p.watch.silentFor(frame) >= waitEarlyProbe
	if p.shortFirst {
		quiet = !frame.LastFrameAt.After(p.watch.activity.RegisteredAt)
		p.shortFirst = false
	}
	if !quiet {
		p.delay = p.watch.quietDelay(0)
	}
	return quiet
}

func (p *waitProbe) accept(ctx context.Context, w *sandboxWait, result waitReadResult) (bool, error) {
	// A frame or reroute during the read means the socket is alive: let it
	// decide, as the TypeScript and Python hubs do (events.ts runEarlyProbe,
	// _events.py _run_early_probe). The
	// read is dropped before its metadata is adopted, whatever state it shows.
	if result.err == nil && p.before != p.watch.activity.Frame() {
		p.delay = p.watch.quietDelay(0)
		return false, nil
	}
	outcome, err := w.accept(result)
	if err != nil {
		if stopped := w.retryReadError(ctx, err, p.retry); stopped != nil {
			return true, stopped
		}
		// A failed probe re-arms on the probes' own schedule, and no sooner
		// than the server's retry hint when that is longer.
		p.delay = max(p.watch.activity.Jitter(waitEarlyProbe), p.retry.remaining())
		return false, nil
	}
	p.retry.succeeded()
	if decided, outcomeErr := w.readOutcome(outcome); decided {
		return true, outcomeErr
	}
	w.spacing.observe(observedState(outcome), result.elapsed)
	// A poll that takes over when the stream closes keeps the spacing too.
	w.lastRead = time.Now().Add(-result.elapsed)
	p.delay = max(p.watch.quietDelay(w.spacing.current()), w.spacing.current())
	return false, nil
}

func (s sandboxWatch) silentFor(frame events.FrameStamp) time.Duration {
	last := frame.LastFrameAt
	if last.Before(s.activity.RegisteredAt) {
		last = s.activity.RegisteredAt
	}
	return time.Since(last)
}

// quietDelay measures silence from this wait's registration, never from an
// older wait on the shared socket. A nonterminal poll also gets the wait's spacing.
func (s sandboxWatch) quietDelay(minimum time.Duration) time.Duration {
	delay := max(minimum, waitEarlyProbe-s.silentFor(s.activity.Frame()))
	if delay <= 0 {
		return 0
	}
	// Go timers have nanosecond precision; rounding down must not spin forever
	// just before the quiet threshold when jitter selects a smaller delay.
	return max(time.Nanosecond, s.activity.Jitter(delay))
}
