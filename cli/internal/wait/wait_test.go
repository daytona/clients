// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package wait

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
)

func TestUntil(t *testing.T) {
	n := 0
	s, err := Until(context.Background(), time.Second, time.Millisecond, func(context.Context, time.Duration) (string, error) {
		n++
		if n < 3 {
			return "pending", nil
		}
		return "running", nil
	}, func(s string) (bool, error) { return s == "running", nil }, nil)
	if err != nil || s != "running" || n != 3 {
		t.Fatal(s, err, n)
	}
}

func TestTimeout(t *testing.T) {
	_, err := Until(context.Background(), 5*time.Millisecond, time.Millisecond, func(context.Context, time.Duration) (string, error) { return "pending", nil }, func(string) (bool, error) { return false, nil }, nil)
	if cerr.ExitCode(err) != cerr.ExitTimeout {
		t.Fatal(err)
	}
	// Commands such as `sandbox wait` have no --no-wait: the hint must apply
	// to every command that waits.
	if hint := cerr.DetailsOf(err).Hint; strings.Contains(hint, "--no-wait") || !strings.Contains(hint, "--timeout") {
		t.Fatalf("hint %q", hint)
	}
}

func TestTerminalError(t *testing.T) {
	_, err := Until(context.Background(), time.Second, time.Millisecond, func(context.Context, time.Duration) (string, error) { return "failed", nil },
		func(s string) (bool, error) {
			if s == "failed" {
				return false, cerr.New(cerr.ExitFailure, "sandbox failed")
			}
			return false, nil
		}, nil)
	if err == nil || cerr.ExitCode(err) != cerr.ExitFailure {
		t.Fatal(err)
	}
}

func TestUntil_passesRemainingDeadlineToGetter(t *testing.T) {
	var remaining time.Duration
	_, err := Until(context.Background(), 50*time.Millisecond, time.Millisecond, func(_ context.Context, left time.Duration) (string, error) {
		remaining = left
		return "done", nil
	}, func(string) (bool, error) { return true, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if remaining <= 0 || remaining > 50*time.Millisecond {
		t.Fatalf("remaining=%s", remaining)
	}
}

// UntilBackoff sleeps the schedule in order and repeats the last entry.
func TestUntilBackoff_followsScheduleThenRepeatsLast(t *testing.T) {
	var sleeps []time.Duration
	prev := time.Now()
	calls := 0
	_, err := UntilBackoff(context.Background(), 5*time.Second, []time.Duration{10 * time.Millisecond, 30 * time.Millisecond, 60 * time.Millisecond},
		func(context.Context, time.Duration) (int, error) {
			now := time.Now()
			if calls > 0 {
				sleeps = append(sleeps, now.Sub(prev))
			}
			prev = now
			calls++
			return calls, nil
		},
		func(n int) (bool, error) { return n >= 5, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Duration{10 * time.Millisecond, 30 * time.Millisecond, 60 * time.Millisecond, 60 * time.Millisecond}
	if len(sleeps) != len(want) {
		t.Fatalf("sleeps %v", sleeps)
	}
	for i, w := range want {
		if sleeps[i] < w || sleeps[i] > w+200*time.Millisecond {
			t.Fatalf("sleep %d = %v, want ≈%v", i, sleeps[i], w)
		}
	}
}

func TestUntilBackoff_timesOutWhenGetterReturnsAfterBudget(t *testing.T) {
	_, err := UntilBackoff(context.Background(), 20*time.Millisecond, []time.Duration{time.Millisecond}, func(context.Context, time.Duration) (string, error) {
		time.Sleep(40 * time.Millisecond)
		return "running", nil
	}, func(string) (bool, error) {
		return true, nil
	}, nil)
	if cerr.ExitCode(err) != cerr.ExitTimeout {
		t.Fatal(err)
	}
}

// requireReadTimeout checks err is the timeout of a wait whose last read
// failed with failure.
func requireReadTimeout(t *testing.T, err, failure error) {
	t.Helper()
	if cerr.ExitCode(err) != cerr.ExitTimeout || !errors.Is(err, failure) {
		t.Fatalf("want a timeout wrapping the failure, got %v", err)
	}
	if !strings.Contains(err.Error(), "the last read failed: "+failure.Error()) {
		t.Fatal(err)
	}
}

func TestUntilPaced_timeoutAfterTransientFailuresCarriesTheLastOne(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given reads that keep failing with a transient error that has a hint.
		failure := cerr.New(cerr.ExitFailure, "GET /sandboxes/sbx: 503 unavailable").WithHint("the API is having trouble")
		pacing := Pacing[string]{
			Next:      func(string, int) time.Duration { return time.Millisecond },
			Transient: func(error, int) (time.Duration, bool) { return 10 * time.Millisecond, true },
		}
		// When the budget runs out.
		_, err := UntilPaced(context.Background(), 35*time.Millisecond, pacing,
			func(context.Context, time.Duration) (string, error) { return "", failure },
			func(string) (bool, error) { return false, nil }, nil)
		// Then the timeout wraps the failure and keeps its hint.
		requireReadTimeout(t, err, failure)
		if hint := cerr.DetailsOf(err).Hint; hint != "the API is having trouble" {
			t.Fatal(hint)
		}
	})
}

func TestUntilPaced_aReadCutByTheDeadlineAfterAFailureCarriesTheFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a read that fails, then one that does not answer before the
		// deadline.
		failure := cerr.New(cerr.ExitFailure, "GET /sandboxes/sbx: 503 unavailable")
		reads := 0
		pacing := Pacing[string]{
			Next:      func(string, int) time.Duration { return time.Millisecond },
			Transient: func(error, int) (time.Duration, bool) { return 10 * time.Millisecond, true },
		}
		// When
		_, err := UntilPaced(context.Background(), time.Second, pacing,
			func(ctx context.Context, _ time.Duration) (string, error) {
				if reads++; reads == 1 {
					return "", failure
				}
				<-ctx.Done()
				return "", ctx.Err()
			},
			func(string) (bool, error) { return false, nil }, nil)
		// Then the timeout carries the failure before the cut read.
		requireReadTimeout(t, err, failure)
	})
}

func TestUntilPaced_aReadThatAnsweredClearsTheFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a read that fails, then reads that answer until the deadline.
		failure := cerr.New(cerr.ExitFailure, "GET /sandboxes/sbx: 503 unavailable")
		reads := 0
		pacing := Pacing[string]{
			Next:      func(string, int) time.Duration { return 10 * time.Millisecond },
			Transient: func(error, int) (time.Duration, bool) { return 10 * time.Millisecond, true },
		}
		// When
		_, err := UntilPaced(context.Background(), 100*time.Millisecond, pacing,
			func(context.Context, time.Duration) (string, error) {
				if reads++; reads == 1 {
					return "", failure
				}
				return "pending", nil
			},
			func(string) (bool, error) { return false, nil }, nil)
		// Then the timeout is the plain one.
		if cerr.ExitCode(err) != cerr.ExitTimeout || errors.Is(err, failure) {
			t.Fatalf("want the plain timeout, got %v", err)
		}
	})
}

func TestUntilPaced_aHintThatArrivesOnceTheBudgetIsSpentIsATimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given a refusal with a zero retry hint judged once the budget is
		// spent.
		failure := cerr.New(cerr.ExitFailure, "GET /sandboxes/sbx: 503 unavailable")
		pacing := Pacing[string]{
			Next: func(string, int) time.Duration { return time.Millisecond },
			Transient: func(error, int) (time.Duration, bool) {
				time.Sleep(time.Second)
				return time.Second, true
			},
			Hint: func(error) (time.Duration, bool) { return time.Nanosecond, true },
		}
		// When
		_, err := UntilPaced(context.Background(), 100*time.Millisecond, pacing,
			func(context.Context, time.Duration) (string, error) { return "", failure },
			func(string) (bool, error) { return false, nil }, nil)
		// Then it is the timeout carrying the refusal, not the refusal.
		requireReadTimeout(t, err, failure)
	})
}

func TestUntilPaced_aRetryHintLongerThanTheTimeLeftReturnsTheFailure(t *testing.T) {
	// Given a read refused with a retry hint longer than the time left.
	failure := cerr.New(cerr.ExitFailure, "GET /sandboxes/sbx: 429 slow down")
	pacing := Pacing[string]{
		Next:      func(string, int) time.Duration { return time.Millisecond },
		Transient: func(error, int) (time.Duration, bool) { return time.Hour, true },
		Hint:      func(error) (time.Duration, bool) { return time.Hour, true },
	}
	started := time.Now()
	// When
	_, err := UntilPaced(context.Background(), 10*time.Minute, pacing,
		func(context.Context, time.Duration) (string, error) { return "", failure },
		func(string) (bool, error) { return false, nil }, nil)
	// Then the refusal itself is returned, at once.
	if err != failure || time.Since(started) > time.Second {
		t.Fatalf("want the refusal at once, got %v after %s", err, time.Since(started))
	}
}
