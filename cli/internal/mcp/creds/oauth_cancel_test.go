// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestHostedOAuthJWKSCanRetryAfterCancelledFetch(t *testing.T) {
	// Given: warmed keys expire, then the caller disconnects during refresh.
	r := newOAuthRig(t)
	require.NoError(t, r.a.Warmup(t.Context()))
	r.clock.add(61 * time.Minute)
	started := make(chan struct{})
	release := make(chan struct{})
	var attempts atomic.Int32
	r.a.options.OAuthTransport = authRoundTrip(func(req *http.Request) (*http.Response, error) {
		if attempts.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-req.Context().Done():
				return nil, req.Context().Err()
			}
		}
		return http.DefaultTransport.RoundTrip(req)
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	first := make(chan error, 1)
	go func() { first <- r.a.Warmup(ctx) }()
	<-started
	cancel()
	require.ErrorIs(t, <-first, context.Canceled)
	close(release)

	// When: a live caller retries immediately, without waiting out backoff.
	err := r.a.Warmup(t.Context())

	// Then: cancellation cannot poison readiness for other callers.
	require.NoError(t, err)
	require.True(t, r.a.Ready())
	require.Equal(t, int32(1), attempts.Load())
}
