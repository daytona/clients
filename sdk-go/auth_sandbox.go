// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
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
	// refreshAfter is when a failed proactive refresh may be tried again, in
	// the cache clock's Unix nanoseconds; zero when none failed.
	refreshAfter atomic.Int64
}

func (s *sandboxCredential) bearer(ctx context.Context) (string, error) {
	current := s.cache.snapshot()
	if !s.mintable || s.cache.fresh(current) {
		return current.token, nil
	}
	if s.mintUnsupported.Load() {
		return s.compatBearer(ctx)
	}
	if s.stillValid(current) && s.cache.now().UnixNano() < s.refreshAfter.Load() {
		return current.token, nil
	}
	token, err := s.cache.resolve(ctx, "", s.mint)
	if err == nil {
		s.refreshAfter.Store(0)
		return token, nil
	}
	switch errorStatus(err) {
	case 405, 501:
		s.mintUnsupported.Store(true)
		return s.compatBearer(ctx)
	case 404:
		return s.sandbox.client.auth.bearer(ctx)
	}
	if !s.stillValid(current) {
		return "", err
	}
	// A failed proactive refresh keeps the still-valid token, and the mint is
	// tried again only after a pause (the API's RetryAfter when longer), so
	// every call in the meantime does not send one.
	if ctx.Err() == nil {
		pause := sandboxTokenRefreshRetry
		var detail *Error
		if errors.As(err, &detail) {
			pause = max(pause, detail.RetryAfter)
		}
		s.refreshAfter.Store(s.cache.now().Add(pause).UnixNano())
	}
	return current.token, nil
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
