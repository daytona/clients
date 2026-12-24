// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/api"
)

// openAfterWaiters returns a waiting hook that closes gate once n requests
// wait on the flight.
func openAfterWaiters(gate chan struct{}, n int32) func() {
	var waiting atomic.Int32
	return func() {
		if waiting.Add(1) == n {
			close(gate)
		}
	}
}

// requireNoBearer checks that an error, and the API error it wraps, carry no
// bearer an upstream repeated.
func requireNoBearer(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	require.NotContains(t, err.Error(), "Bearer ey")
	require.Contains(t, err.Error(), "Bearer [redacted]")
	var upstream *api.APIError
	require.ErrorAs(t, err, &upstream)
	require.Equal(t, http.StatusForbidden, upstream.Status)
	require.NotContains(t, upstream.TraceID+upstream.Message+fmt.Sprint(upstream.Body), "Bearer ey")
}

func TestCoalescedProjectExchangeSharesNoBearer(t *testing.T) {
	// Given: two requests of one sign-in, each with its own redaction set, and
	// a project exchange whose refusal repeats the bearer it was sent with.
	r := newOAuthRig(t)
	r.projectStatus.Store(http.StatusForbidden)
	r.projectBody.Store(`{"code":"FORBIDDEN","message":"saw {authorization}","source":"API"}`)
	r.projectGate = make(chan struct{})
	r.a.oauth.prFlights.waiting = openAfterWaiters(r.projectGate, 2)
	bearer := r.clientToken(nil)
	providers := make([]Credentials, 2)
	var wg sync.WaitGroup
	// When: both authenticate while one exchange is in flight.
	for i := range providers {
		wg.Go(func() {
			ctx := WithTokenRedaction(t.Context(), bearer)
			provider, _, err := r.a.Authenticate(ctx, AuthenticationRequest{Bearer: bearer, Project: testProject})
			if err != nil {
				t.Error(err)
				return
			}
			providers[i] = provider
		})
	}
	wg.Wait()
	// Then: one exchange answered both, and neither refusal holds its bearer.
	require.Equal(t, int32(1), r.projectCalls.Load())
	for _, provider := range providers {
		require.NotNil(t, provider)
		_, err := provider.API(t.Context())
		var refusal *ExchangeRefusal
		require.ErrorAs(t, err, &refusal)
		requireNoBearer(t, err)
	}
}

func TestCoalescedSandboxLookupSharesNoBearer(t *testing.T) {
	// Given: two requests of one sign-in, and a sandbox read whose refusal
	// repeats the project token it was sent with.
	r := newOAuthRig(t)
	bearer := r.clientToken(nil)
	providers := make([]Credentials, 2)
	for i := range providers {
		provider, _, err := r.a.Authenticate(WithTokenRedaction(t.Context(), bearer),
			AuthenticationRequest{Bearer: bearer, Project: testProject})
		require.NoError(t, err)
		providers[i] = provider
	}
	r.sandboxStatus.Store(http.StatusForbidden)
	r.sandboxGate = make(chan struct{})
	r.a.sandboxes.flights.waiting = openAfterWaiters(r.sandboxGate, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	// When: both look the sandbox up while one lookup is in flight.
	for i, provider := range providers {
		wg.Go(func() {
			_, errs[i] = provider.Sandbox(WithTokenRedaction(t.Context(), bearer), "s1")
		})
	}
	wg.Wait()
	// Then: neither error holds the project token.
	for _, err := range errs {
		requireNoBearer(t, err)
	}
}

func TestShareableErrorKeepsTheErrorsClassification(t *testing.T) {
	// Given: errors that hold a credential of the request, as an upstream
	// error, an exchange refusal and a cancelled wait.
	ctx := WithTokenRedaction(t.Context(), "secret-token")
	upstream := &api.APIError{Status: http.StatusForbidden, Code: "FORBIDDEN", Message: "saw secret-token",
		Body: map[string]any{"detail": []any{"secret-token"}, "secret-token": "key"}, Method: "GET", Path: "/sandboxes/s1"}
	refusal := &ExchangeRefusal{Err: fmt.Errorf("exchange: %w", upstream)}
	cancelled := fmt.Errorf("lookup of secret-token: %w", context.Canceled)
	// When
	sharedRefusal := ShareableError(ctx, refusal)
	sharedCancel := ShareableError(ctx, cancelled)
	// Then: no text or field holds the credential, the types still match, and
	// the original error is unchanged.
	require.NotContains(t, sharedRefusal.Error(), "secret-token")
	var gotRefusal *ExchangeRefusal
	require.ErrorAs(t, sharedRefusal, &gotRefusal)
	var gotUpstream *api.APIError
	require.ErrorAs(t, sharedRefusal, &gotUpstream)
	require.Equal(t, http.StatusForbidden, gotUpstream.Status)
	require.Equal(t, "FORBIDDEN", gotUpstream.Code)
	require.Equal(t, "saw [redacted]", gotUpstream.Message)
	require.Equal(t, map[string]any{"detail": []any{"[redacted]"}, "[redacted]": "key"}, gotUpstream.Body)
	require.Equal(t, "saw secret-token", upstream.Message)
	require.Equal(t, "key", upstream.Body["secret-token"])
	require.ErrorIs(t, sharedCancel, context.Canceled)
	require.Equal(t, "lookup of [redacted]: context canceled", sharedCancel.Error())
}

func TestShareableErrorReturnsAnErrorWithoutCredentialsAsItIs(t *testing.T) {
	// Given
	ctx := WithTokenRedaction(t.Context(), "secret-token")
	plain := &api.APIError{Status: http.StatusNotFound, Message: "not found"}
	// When / Then
	require.Same(t, plain, ShareableError(ctx, plain))
	require.NoError(t, ShareableError(ctx, nil))
	failure := authUnavailable()
	require.Same(t, failure, ShareableError(ctx, failure))
}

func TestShareableErrorChecksTheAPIErrorsFieldsBeyondItsText(t *testing.T) {
	// Given: a credential only in the body of an API error, outside its text.
	ctx := WithTokenRedaction(t.Context(), "secret-token")
	upstream := &api.APIError{Status: http.StatusForbidden, Message: "refused", Body: map[string]any{"echo": "secret-token"}}
	// When
	shared := ShareableError(ctx, errors.Join(errors.New("first"), upstream))
	// Then
	var got *api.APIError
	require.ErrorAs(t, shared, &got)
	require.Equal(t, "[redacted]", got.Body["echo"])
	require.False(t, strings.Contains(fmt.Sprint(got.Body), "secret-token"))
}

func TestShareableErrorKeepsTheChainsPartsWithoutCredentials(t *testing.T) {
	// Given: a credential in a wrapper's text, around a sentinel and an
	// authentication failure that hold none.
	ctx := WithTokenRedaction(t.Context(), "secret-token")
	failure := authUnavailable()
	err := fmt.Errorf("mint with secret-token: %w", errors.Join(errAccess, failure))
	// When
	shared := ShareableError(ctx, err)
	// Then
	require.NotContains(t, shared.Error(), "secret-token")
	require.ErrorIs(t, shared, errAccess)
	var got *AuthenticationError
	require.ErrorAs(t, shared, &got)
	require.Same(t, failure, got)
}

// rotatingKeys hands out a new API key on every call, as a profile does when
// its sign-in refreshes between two requests.
type rotatingKeys struct {
	base  string
	calls atomic.Int32
}

func (p *rotatingKeys) API(ctx context.Context) (*api.Client, error) {
	key := fmt.Sprintf("dtn_rotating_key_%d", p.calls.Add(1))
	ObserveToken(ctx, key)
	return api.New(p.base, key, "test"), nil
}
func (p *rotatingKeys) APIForRegion(ctx context.Context, _ string) (*api.Client, error) {
	return p.API(ctx)
}
func (*rotatingKeys) InvalidateAPI(string) {}
func (*rotatingKeys) Project() Project     { return Project{ID: testProject, OrgID: testOrg} }
func (*rotatingKeys) Kind() Kind           { return KindAPIKey }

func TestCoalescedConnectionMintSharesNoKey(t *testing.T) {
	// Given: two requests of one connection, each holding a different key, and
	// a sandbox read whose refusal repeats the key it was sent with.
	gate := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		<-gate
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `{"code":"FORBIDDEN","message":%q}`, "saw "+req.Header.Get("Authorization"))
	}))
	t.Cleanup(server.Close)
	resolver := NewSandboxResolver(&rotatingKeys{base: server.URL})
	resolver.waiting = openAfterWaiters(gate, 2)
	errs := make([]error, 2)
	var wg sync.WaitGroup
	// When: both mint access to one sandbox while one mint is in flight.
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = resolver.Sandbox(WithTokenRedaction(t.Context(), ""), "s1")
		})
	}
	wg.Wait()
	// Then: neither error holds a key.
	for _, err := range errs {
		require.Error(t, err)
		require.NotContains(t, err.Error(), "dtn_rotating_key")
		require.Contains(t, err.Error(), "Bearer [redacted]")
	}
}
