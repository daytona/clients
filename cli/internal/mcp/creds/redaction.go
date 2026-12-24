// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"bytes"
	"context"
	"encoding/json"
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

// RedactTokens removes known request credentials from upstream-derived text,
// as written or as a JSON string escapes them: structured results are scrubbed
// in their JSON form.
func RedactTokens(ctx context.Context, text string) string {
	state, ok := ctx.Value(redactionKey{}).(*tokenRedaction)
	if !ok {
		return text
	}
	state.mu.Lock()
	var forms []string
	for _, token := range state.tokens {
		forms = append(forms, tokenForms(token)...)
	}
	state.mu.Unlock()
	// Longest first, so a form that contains another is replaced whole.
	slices.SortFunc(forms, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	forms = slices.Compact(forms)
	pairs := make([]string, 0, 2*len(forms))
	for _, form := range forms {
		pairs = append(pairs, form, "[redacted]")
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

// HoldsToken reports whether bytes that cannot be scrubbed, such as an image,
// contain a credential of this request in any form RedactTokens replaces.
func HoldsToken(ctx context.Context, data []byte) bool {
	state, ok := ctx.Value(redactionKey{}).(*tokenRedaction)
	if !ok || len(data) == 0 {
		return false
	}
	state.mu.Lock()
	tokens := slices.Clone(state.tokens)
	state.mu.Unlock()
	for _, token := range tokens {
		for _, form := range tokenForms(token) {
			if bytes.Contains(data, []byte(form)) {
				return true
			}
		}
	}
	return false
}

// tokenForms returns a credential as written and as JSON string content
// escapes it: with and without HTML escaping, and with "/" escaped as "\/".
func tokenForms(token string) []string {
	forms := []string{token}
	for _, escapeHTML := range []bool{true, false} {
		var encoded strings.Builder
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(escapeHTML)
		if encoder.Encode(token) != nil {
			continue
		}
		quoted := strings.TrimSuffix(encoded.String(), "\n")
		escaped := quoted[1 : len(quoted)-1]
		forms = append(forms, escaped, strings.ReplaceAll(escaped, "/", `\/`))
	}
	return forms
}
