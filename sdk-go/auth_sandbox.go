// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// sandboxTokenRefreshRetry is how long requests keep using a still-valid
// sandbox token after its proactive refresh failed, before the refresh is
// tried again (longer when the API's RetryAfter says so).
const sandboxTokenRefreshRetry = 5 * time.Second

type sandboxCredential struct {
	sandbox         *Sandbox
	cache           tokenCache
	mintable        bool
	mintUnsupported atomic.Bool
	// refreshAfter is when a failed proactive refresh may be tried again (a
	// cache-clock time, compared on its monotonic reading); zero when none failed.
	refreshMu    sync.Mutex
	refreshAfter time.Time
}

func (s *sandboxCredential) bearer(ctx context.Context) (string, error) {
	current := s.cache.snapshot()
	if !s.mintable || s.cache.fresh(current) {
		return current.token, nil
	}
	if s.mintUnsupported.Load() {
		return s.compatBearer(ctx)
	}
	if s.refreshPaused() {
		// Read the cache again: a concurrent 401 re-mint may have replaced or
		// dropped the token since the snapshot above.
		if latest := s.cache.snapshot(); s.stillValid(latest) {
			return latest.token, nil
		}
	}
	token, err := s.cache.resolve(ctx, "", s.mint)
	if err == nil {
		s.pauseRefresh(0)
		return token, nil
	}
	switch errorStatus(err) {
	case 405, 501:
		s.mintUnsupported.Store(true)
		return s.compatBearer(ctx)
	case 404:
		return s.sandbox.client.auth.bearer(ctx)
	}
	// Read the cache again: a concurrent 401 re-mint may have replaced or
	// dropped the token since the snapshot above.
	latest := s.cache.snapshot()
	if !s.stillValid(latest) {
		return "", err
	}
	// A failed proactive refresh keeps the still-valid token, and the mint is
	// tried again only after a pause (the API's RetryAfter when longer), so
	// every call in the meantime does not send one. A caller whose context
	// ended pauses it too: the shared mint runs on and may fail with nobody to
	// see it, while one that succeeds refreshes the cache, which bypasses the
	// pause.
	pause := sandboxTokenRefreshRetry
	var detail *Error
	if errors.As(err, &detail) {
		pause = max(pause, detail.RetryAfter)
	}
	s.pauseRefresh(pause)
	return latest.token, nil
}

// refreshPaused reports whether a failed proactive refresh is still pausing.
func (s *sandboxCredential) refreshPaused() bool {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	return !s.refreshAfter.IsZero() && s.cache.now().Before(s.refreshAfter)
}

// pauseRefresh holds the next proactive refresh back for pause; zero clears it.
func (s *sandboxCredential) pauseRefresh(pause time.Duration) {
	s.refreshMu.Lock()
	defer s.refreshMu.Unlock()
	if pause <= 0 {
		s.refreshAfter = time.Time{}
		return
	}
	s.refreshAfter = s.cache.now().Add(pause)
}

// stillValid reports whether token has a known expiry that has not passed.
func (s *sandboxCredential) stillValid(token cachedToken) bool {
	return token.token != "" && !token.expiresAt.IsZero() && s.cache.now().Before(token.expiresAt)
}

func (s *sandboxCredential) compatBearer(ctx context.Context) (string, error) {
	current := s.cache.snapshot()
	if current.token != "" && (current.expiresAt.IsZero() || s.cache.now().Before(current.expiresAt)) {
		return current.token, nil
	}
	return s.sandbox.client.auth.bearer(ctx)
}

func (s *sandboxCredential) unauthorized(ctx context.Context, rejected string) (string, error) {
	if !s.mintable {
		return "", nil
	}
	if s.mintUnsupported.Load() {
		return s.apiRetry(ctx, rejected)
	}
	token, err := s.cache.resolve(ctx, rejected, s.mint)
	if err == nil {
		if token == rejected {
			return "", nil
		}
		return token, nil
	}
	switch errorStatus(err) {
	case 405, 501:
		s.mintUnsupported.Store(true)
		return s.apiRetry(ctx, rejected)
	case 404:
		return s.apiRetry(ctx, rejected)
	case 403:
		return "", err
	default:
		if ctx.Err() != nil {
			return "", transportError(ctx, err)
		}
		return "", nil // Preserve the actionable toolbox 401 when re-minting fails.
	}
}

func (s *sandboxCredential) apiRetry(ctx context.Context, rejected string) (string, error) {
	provider := s.sandbox.client.auth
	token, err := provider.bearer(ctx)
	if err != nil {
		return "", err
	}
	if token == rejected {
		token, err = provider.unauthorized(ctx, rejected)
		if err != nil {
			return "", err
		}
	}
	if token == "" || token == rejected {
		return "", nil
	}
	s.cache.mu.Lock()
	if s.cache.value.token == rejected {
		s.cache.value = cachedToken{}
	}
	s.cache.mu.Unlock()
	return token, nil
}

func errorStatus(err error) int {
	var sdkError *Error
	if errors.As(err, &sdkError) {
		return sdkError.StatusCode
	}
	return 0
}

func (s *sandboxCredential) mint(ctx context.Context) (cachedToken, error) {
	segment, err := pathSegment(s.sandbox.id)
	if err != nil {
		return cachedToken{}, err
	}
	var raw JSONValue
	request := apiRequest{
		Method: "POST", Path: "/sandboxes/" + segment + "/access-token", Body: struct{}{}, Result: &raw,
	}
	if requestErr := s.sandbox.client.api().do(ctx, request); requestErr != nil {
		return cachedToken{}, requestErr
	}
	token, err := parseSandboxAccessToken(raw, false)
	if err != nil {
		return cachedToken{}, err
	}
	result := cachedToken{token: token.AccessToken}
	if !token.ExpiresAt.IsZero() {
		result.expiresAt, result.refreshAt = token.ExpiresAt, token.ExpiresAt.Add(-time.Minute)
	}
	return result, nil
}

func checkTokenPorts(object jsonObject) error {
	_, err := sandboxTokenPorts(object)
	return err
}
