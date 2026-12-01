// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostedOAuthJWKSCanRetryAfterCancelledFetch(t *testing.T) {
	// Given: the first JWKS fetch is cancelled by its originating request.
	r := newOAuthRig(t)
	started := make(chan struct{})
	var attempts atomic.Int32
	r.a.options.OAuthTransport = authRoundTrip(func(req *http.Request) (*http.Response, error) {
		if attempts.Add(1) == 1 {
			close(started)
			<-req.Context().Done()
			return nil, req.Context().Err()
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

	// When: a live caller retries immediately, without waiting out backoff.
	err := r.a.Warmup(t.Context())

	// Then: cancellation cannot poison readiness for other callers.
	require.NoError(t, err)
	require.True(t, r.a.Ready())
	require.Equal(t, int32(2), attempts.Load())
}
