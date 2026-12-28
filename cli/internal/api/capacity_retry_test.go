// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"testing"
	"testing/synctest"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestRetryCapacity_selectsOnlySafeRefusals(t *testing.T) {
	for _, tc := range []struct {
		status       int
		code, source string
		retry        bool
	}{
		{503, "SERVICE_UNAVAILABLE", "DAYTONA_API", true},
		{503, "FUTURE_CODE", "DAYTONA_API", true},
		{503, "", "DAYTONA_API", true},
		{503, "LIMIT_EXCEEDED", "DAYTONA_API", true},
		{429, "RATE_LIMITED", "DAYTONA_API", true},
		{429, "OVERLOADED", "DAYTONA_API", true},
		{429, "", "DAYTONA_API", true},
		{429, "LIMIT_EXCEEDED", "DAYTONA_API", false},
		{503, "SERVICE_UNAVAILABLE", "DAYTONA_PROXY", true},
		{503, "SERVICE_UNAVAILABLE", "", true},
		{429, "RATE_LIMITED", "DAYTONA_ROUTER", true},
		{500, "INTERNAL_ERROR", "DAYTONA_API", false},
		{502, "", "DAYTONA_API", false},
		{504, "", "DAYTONA_API", false},
		{409, "SANDBOX_TRANSITION_IN_PROGRESS", "DAYTONA_API", false},
		{401, "", "DAYTONA_API", false},
		{403, "", "DAYTONA_API", false},
		{402, "", "DAYTONA_API", false},
	} {
		t.Run(fmt.Sprintf("%d/%s/%s", tc.status, tc.code, tc.source), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given
				refusal := fmt.Errorf("wrapped: %w", &APIError{Status: tc.status, Code: tc.code, Source: tc.source})
				calls := 0
				// When
				_, err := New("", "", "").RetryCapacity(t.Context(), time.Minute, func() error {
					calls++
					if calls == 1 {
						return refusal
					}
					return nil
				})
				// Then
				if tc.retry {
					require.NoError(t, err)
					require.Equal(t, 2, calls)
				} else {
					require.Same(t, refusal, err)
					require.Equal(t, 1, calls)
				}
			})
		})
	}
}

func TestRetryCapacity_usesRetryHints(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   any
		header string
		delay  time.Duration
	}{
		{"body precedes header", float64(3), "7", 3 * time.Second},
		{"fractional body", 0.25, "", 250 * time.Millisecond},
		{"numeric header", nil, "4", 4 * time.Second},
		{"fractional header", nil, "0.5", 500 * time.Millisecond},
		{"invalid body uses header", "3", "2", 2 * time.Second},
		{"invalid header", nil, "tomorrow", time.Second},
		{"negative body", float64(-2), "", time.Second},
		{"zero body", float64(0), "4", 0},
		{"zero header", nil, "0", 0},
		{"body above backoff cap", float64(14), "", 14 * time.Second},
		{"nan header", nil, "NaN", time.Second},
		{"inf header", nil, "+Inf", time.Second},
		{"oversized hint", math.MaxFloat64, "", time.Duration(math.MaxInt64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given
				refusal := &APIError{Body: map[string]any{"retry_after_seconds": tc.body}, RetryAfter: tc.header}
				// When
				got := capacityRetryDelay(refusal, time.Second)
				// Then
				require.Equal(t, tc.delay, got)
			})
		})
	}
}

func TestRetryCapacity_usesHTTPDateHint(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		refusal := &APIError{RetryAfter: time.Now().Add(8 * time.Second).UTC().Format(http.TimeFormat)}
		// When
		got := capacityRetryDelay(refusal, time.Second)
		// Then
		require.Equal(t, 8*time.Second, got)
	})
}

func TestRetryCapacity_expiredHTTPDateIsImmediate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		refusal := &APIError{RetryAfter: time.Now().Add(-time.Second).UTC().Format(http.TimeFormat)}
		// When
		got := capacityRetryDelay(refusal, time.Second)
		// Then
		require.Zero(t, got)
	})
}

func TestRetryCapacity_millisecondHintPrecedesSecondsAndHeader(t *testing.T) {
	// Given
	refusal := &APIError{Body: map[string]any{"retryAfterMs": float64(250), "retry_after_seconds": float64(4)}, RetryAfter: "8"}
	// When
	got := capacityRetryDelay(refusal, time.Second)
	// Then
	require.Equal(t, 250*time.Millisecond, got)
}

func TestRetryCapacity_backsOffUntilNextRetryCannotFit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given
		start := time.Now()
		var attempts []time.Duration
		var last error
		// When
		_, err := New("", "", "").RetryCapacity(t.Context(), 36*time.Second, func() error {
			attempts = append(attempts, time.Since(start))
			last = fmt.Errorf("attempt %d: %w", len(attempts), &APIError{Status: 503, Source: "DAYTONA_API"})
			return last
		})
		// Then
		require.Equal(t, []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second, 15 * time.Second, 25 * time.Second, 35 * time.Second}, attempts)
		require.Same(t, last, err)
	})
}

func TestRetryCapacity_cancelsPauseWithoutAnotherAttempt(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprint(deadline), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given
				ctx, cancel := context.WithCancel(t.Context())
				if deadline {
					ctx, cancel = context.WithTimeout(t.Context(), 250*time.Millisecond)
				}
				defer cancel()
				if !deadline {
					go func() { synctest.Wait(); cancel() }()
				}
				calls := 0
				// When
				_, err := New("", "", "").RetryCapacity(ctx, time.Minute, func() error {
					calls++
					return &APIError{Status: 429, Source: "DAYTONA_API"}
				})
				// Then
				wantErr, wantExit := context.Canceled, cerr.ExitInterrupted
				if deadline {
					wantErr, wantExit = context.DeadlineExceeded, cerr.ExitTimeout
				}
				require.ErrorIs(t, err, wantErr)
				require.Equal(t, wantExit, cerr.ExitCode(err))
				require.Equal(t, 1, calls)
			})
		})
	}
}

func TestRetryCapacity_preservesAdmittedRequestResult(t *testing.T) {
	for _, accepted := range []bool{false, true} {
		t.Run(fmt.Sprint(accepted), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Given: an admitted retry takes longer than the remaining retry budget.
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				uncertain := errors.New("connection lost after sending")
				calls := 0
				// When
				remaining, err := New("", "", "").RetryCapacity(ctx, 2*time.Second, func() error {
					calls++
					if calls == 1 {
						return &APIError{Status: 503, Source: "DAYTONA_API"}
					}
					<-time.After(3 * time.Second)
					require.NoError(t, ctx.Err(), "retry window must not cancel an admitted POST")
					if accepted {
						return nil
					}
					return uncertain
				})
				// Then
				if accepted {
					require.NoError(t, err)
				} else {
					require.Same(t, uncertain, err)
				}
				require.Equal(t, time.Second, remaining)
				require.Equal(t, 2, calls)
			})
		})
	}
}

func TestRetryCapacity_keepsFullReadinessBudget_whenFirstAttemptSucceeds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: the accepted request itself lasts longer than the retry budget.
		calls := 0
		// When
		remaining, err := New("", "", "").RetryCapacity(t.Context(), 2*time.Second, func() error {
			calls++
			<-time.After(3 * time.Second)
			return nil
		})
		// Then: without a refusal, readiness gets its original timeout.
		require.NoError(t, err)
		require.Equal(t, 1, calls)
		require.Equal(t, 2*time.Second, remaining)
	})
}

func TestTransientRead_aRefusedCertificateOrUnknownHostIsNotTransient(t *testing.T) {
	noResponse := func(cause error) error {
		return &url.Error{Op: "Get", URL: "https://api.example/sandboxes/sbx", Err: cause}
	}
	for name, cause := range map[string]error{
		"unknown authority": x509.UnknownAuthorityError{},
		"host name":         x509.HostnameError{Host: "api.example"},
		"verification":      &tls.CertificateVerificationError{Err: x509.UnknownAuthorityError{}},
		"no such host":      &net.DNSError{Err: "no such host", Name: "api.example", IsNotFound: true},
	} {
		_, transient := TransientRead(noResponse(cause), time.Second)
		require.False(t, transient, name)
	}
	for name, cause := range map[string]error{
		"connection reset":    errors.New("connection reset by peer"),
		"temporary dns error": &net.DNSError{Err: "server misbehaving", Name: "api.example", IsTemporary: true},
	} {
		_, transient := TransientRead(noResponse(cause), time.Second)
		require.True(t, transient, name)
	}
}
