// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type capacityTransport func(*http.Request) (*http.Response, error)

func (transport capacityTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return transport(r)
}

type capacityBody struct {
	io.Reader
	closed bool
}

func (body *capacityBody) Close() error {
	body.closed = true
	return nil
}

func TestRetryCapacity_closesRefusalBeforeReplayingJSON(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: a real API client with a wire-level, in-memory transport.
		client := New("https://api.example", "k", "")
		calls := 0
		start := time.Now()
		refusal := &capacityBody{Reader: strings.NewReader(`{"code":"FUTURE_CODE","retryAfterMs":250,"retry_after_seconds":8}`)}
		client.HTTP.Transport = capacityTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			body, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"wait_seconds":5,"name":"box"}`, string(body))
			require.Equal(t, "fixed-key", r.Header.Get("Idempotency-Key"))
			if calls == 1 {
				<-time.After(2 * time.Second)
				return &http.Response{StatusCode: 503, Header: http.Header{"Retry-After": {"9"}}, Body: refusal}, nil
			}
			require.True(t, refusal.closed)
			<-time.After(3 * time.Second)
			return &http.Response{StatusCode: 204, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
		})
		// When
		remaining, err := client.RetryCapacity(t.Context(), 10*time.Second, func() error {
			return client.DoWithHeaders(t.Context(), http.MethodPost, "/sandboxes", nil,
				http.Header{"Idempotency-Key": {"fixed-key"}}, map[string]any{"wait_seconds": 5, "name": "box"}, nil)
		})
		// Then: milliseconds beat seconds and the header, without leaking a body.
		require.NoError(t, err)
		require.Equal(t, 2, calls)
		require.Equal(t, 5250*time.Millisecond, time.Since(start))
		require.Equal(t, 7750*time.Millisecond, remaining)
	})
}

func TestRetryCapacity_doesNotRetryUncertainTransportFailures(t *testing.T) {
	// Given: failures with no HTTP refusal envelope.
	for _, failure := range []error{io.ErrUnexpectedEOF, context.DeadlineExceeded, errors.New("connection reset")} {
		t.Run(failure.Error(), func(t *testing.T) {
			client := New("https://api.example", "", "")
			calls := 0
			client.HTTP.Transport = capacityTransport(func(*http.Request) (*http.Response, error) {
				calls++
				return nil, failure
			})
			// When
			_, err := client.RetryCapacity(t.Context(), time.Minute, func() error {
				return client.Do(t.Context(), http.MethodPost, "/sandboxes", nil, nil, nil)
			})
			// Then
			require.ErrorIs(t, err, failure)
			require.Equal(t, 1, calls)
		})
	}
}
