// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"slices"
	"strings"
	"sync"
)

type redactionKey struct{}

type tokenRedaction struct {
	mu     sync.Mutex
	tokens []string
}

// WithTokenRedaction scopes credential scrubbing to one request, never a cache.
// Nested users share the set so a refreshed credential is scrubbed as well.
func WithTokenRedaction(ctx context.Context, bearer string) context.Context {
	if _, ok := ctx.Value(redactionKey{}).(*tokenRedaction); !ok {
		ctx = context.WithValue(ctx, redactionKey{}, &tokenRedaction{})
	}
	ObserveToken(ctx, bearer)
	return ctx
}

// ObserveToken records a credential used by this request, including retries.
func ObserveToken(ctx context.Context, token string) {
	state, ok := ctx.Value(redactionKey{}).(*tokenRedaction)
	if !ok || token == "" {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if !slices.Contains(state.tokens, token) {
		state.tokens = append(state.tokens, token)
		// Replace longer tokens first when one credential contains another.
		slices.SortFunc(state.tokens, func(a, b string) int { return len(b) - len(a) })
	}
}

// RedactTokens removes known request credentials from upstream-derived text.
func RedactTokens(ctx context.Context, text string) string {
	state, ok := ctx.Value(redactionKey{}).(*tokenRedaction)
	if !ok {
		return text
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	pairs := make([]string, 0, 2*len(state.tokens))
	for _, token := range state.tokens {
		pairs = append(pairs, token, "[redacted]")
	}
	return strings.NewReplacer(pairs...).Replace(text)
}
