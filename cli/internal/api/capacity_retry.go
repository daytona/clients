// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/cerr"
)

// RetryCapacity retries only HTTP capacity refusals: 503, or 429
// except LIMIT_EXCEEDED. Callers opt in only for sandbox create/start/resume
// without --no-wait. The budget admits attempts; it never shortens an admitted
// request's timeout or caller context. Only refused attempts and retry pauses
// reduce the returned readiness budget, not the accepted request's duration.
// Responses have already been closed by the transport before attempt returns.
func (c *Client) RetryCapacity(ctx context.Context, budget time.Duration, attempt func() error) (remaining time.Duration, err error) {
	var deadline time.Time
	backoff := time.Second
	for {
		if ctxErr := cerr.FromContext(ctx); ctxErr != nil {
			return 0, ctxErr
		}
		attemptStarted := time.Now()
		if deadline.IsZero() {
			deadline = attemptStarted.Add(budget)
		}
		remaining = max(0, deadline.Sub(attemptStarted))
		// A late retry can overrun the budget by the create's short server hold.
		err = attempt()
		var refusal *APIError
		if !errors.As(err, &refusal) ||
			(refusal.Status != http.StatusServiceUnavailable &&
				(refusal.Status != http.StatusTooManyRequests || refusal.Code == CodeLimitExceeded)) {
			return remaining, err
		}
		if ctxErr := cerr.FromContext(ctx); ctxErr != nil {
			return 0, ctxErr
		}
		delay := capacityRetryDelay(refusal, backoff)
		if time.Until(deadline) <= delay {
			return 0, err
		}
		if c.Debug != nil {
			c.Debug("~ %d capacity refused; retrying in %s", refusal.Status, delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return 0, cerr.FromContext(ctx)
		case <-timer.C:
		}
		if !time.Now().Before(deadline) {
			if ctxErr := cerr.FromContext(ctx); ctxErr != nil {
				return 0, ctxErr
			}
			return 0, err
		}
		backoff = min(2*backoff, 10*time.Second)
	}
}

// TransientRead reports whether a failed read may be sent again: a 503, a 429
// other than LIMIT_EXCEEDED, or a request that got no response (unless its
// certificate was refused or its host name does not exist). delay is the
// server's retry hint (body, then Retry-After) when it is longer than
// fallback, else fallback: a hint of zero or a few milliseconds does not send
// the reads back to back.
//
// A request that got no response is checked first: a lookup that failed to
// reach the region catalog after the home region's 404 joins both, and the
// 404 is not what failed.
func TransientRead(err error, fallback time.Duration) (delay time.Duration, transient bool) {
	var noResponse *url.Error
	if errors.As(err, &noResponse) {
		if lastingTransportFailure(err) {
			return 0, false
		}
		return fallback, true
	}
	var refusal *APIError
	if errors.As(err, &refusal) {
		if refusal.Status == http.StatusServiceUnavailable ||
			(refusal.Status == http.StatusTooManyRequests && refusal.Code != CodeLimitExceeded) {
			return max(capacityRetryDelay(refusal, fallback), fallback), true
		}
	}
	return 0, false
}

// RetryHint is the retry hint (body, then Retry-After) of a 503 or of a 429
// other than LIMIT_EXCEEDED, when the server gave one.
func RetryHint(err error) (time.Duration, bool) {
	var refusal *APIError
	if !errors.As(err, &refusal) || (refusal.Status != http.StatusServiceUnavailable &&
		(refusal.Status != http.StatusTooManyRequests || refusal.Code == CodeLimitExceeded)) {
		return 0, false
	}
	hint := capacityRetryDelay(refusal, -1)
	return hint, hint >= 0
}

func capacityRetryDelay(refusal *APIError, fallback time.Duration) time.Duration {
	if milliseconds, ok := refusal.Body["retryAfterMs"].(float64); ok {
		if delay, valid := capacityRetrySeconds(milliseconds / 1000); valid {
			return delay
		}
	}
	if seconds, ok := refusal.Body["retry_after_seconds"].(float64); ok {
		if delay, valid := capacityRetrySeconds(seconds); valid {
			return delay
		}
	}
	header := strings.TrimSpace(refusal.RetryAfter)
	if seconds, err := strconv.ParseFloat(header, 64); err == nil {
		if delay, valid := capacityRetrySeconds(seconds); valid {
			return delay
		}
	}
	if date, err := http.ParseTime(header); err == nil {
		return max(0, time.Until(date))
	}
	return fallback
}

func capacityRetrySeconds(seconds float64) (time.Duration, bool) {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return 0, false
	}
	if seconds == 0 {
		return 0, true
	}
	if seconds >= float64(math.MaxInt64)/float64(time.Second) {
		return time.Duration(math.MaxInt64), true
	}
	return max(1, time.Duration(seconds*float64(time.Second))), true
}

// lastingTransportFailure reports a request that got no response for a
// reason asking again will not change: the server's certificate was refused,
// or its host name does not exist.
func lastingTransportFailure(err error) bool {
	var unknownAuthority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var invalid x509.CertificateInvalidError
	var verification *tls.CertificateVerificationError
	var dns *net.DNSError
	return errors.As(err, &unknownAuthority) || errors.As(err, &hostname) || errors.As(err, &invalid) ||
		errors.As(err, &verification) || (errors.As(err, &dns) && dns.IsNotFound)
}
