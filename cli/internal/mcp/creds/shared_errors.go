// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"context"
	"errors"

	"github.com/daytona/clients/cli/internal/api"
)

// ShareableError returns err as another request may receive it: without any
// credential this request recorded. The redaction set is per request, so a
// result shared between requests (a coalesced lookup) is scrubbed where it is
// produced; a waiting request could not scrub a credential it never saw.
// An error holding none is returned as it is. Otherwise the copy has the
// scrubbed text and wraps every part of the original chain that holds no
// credential, a scrubbed copy of each API error that does, and an exchange
// refusal, so errors.Is and errors.As classify it as before.
func ShareableError(ctx context.Context, err error) error {
	if err == nil || !holdsCredential(ctx, err) {
		return err
	}
	shared := error(&scrubbedError{text: RedactTokens(ctx, err.Error()), causes: shareableParts(ctx, err, nil)})
	var refusal *ExchangeRefusal
	if errors.As(err, &refusal) {
		shared = &ExchangeRefusal{Err: shared}
	}
	return shared
}

type scrubbedError struct {
	text   string
	causes []error
}

func (e *scrubbedError) Error() string   { return e.text }
func (e *scrubbedError) Unwrap() []error { return e.causes }

func unwrapAll(err error) []error {
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		if inner := wrapped.Unwrap(); inner != nil {
			return []error{inner}
		}
	case interface{ Unwrap() []error }:
		return wrapped.Unwrap()
	}
	return nil
}

// holdsCredential reports whether err's text, an API error's fields, or
// anything err wraps holds a credential of this request.
func holdsCredential(ctx context.Context, err error) bool {
	if RedactTokens(ctx, err.Error()) != err.Error() {
		return true
	}
	if upstream, ok := err.(*api.APIError); ok && redactAPIError(ctx, upstream) != upstream {
		return true
	}
	for _, inner := range unwrapAll(err) {
		if inner != nil && holdsCredential(ctx, inner) {
			return true
		}
	}
	return false
}

// shareableParts collects the largest parts of err's chain that hold no
// credential, and a scrubbed copy of each API error that does.
func shareableParts(ctx context.Context, err error, parts []error) []error {
	if !holdsCredential(ctx, err) {
		return append(parts, err)
	}
	if upstream, ok := err.(*api.APIError); ok {
		return append(parts, redactAPIError(ctx, upstream))
	}
	for _, inner := range unwrapAll(err) {
		if inner != nil {
			parts = shareableParts(ctx, inner, parts)
		}
	}
	return parts
}

// redactAPIError returns e itself when no field holds a credential of this
// request, else a copy with every string field and the body scrubbed.
func redactAPIError(ctx context.Context, e *api.APIError) *api.APIError {
	scrubbed := *e
	changed := false
	for _, field := range []*string{&scrubbed.Code, &scrubbed.Message, &scrubbed.Source, &scrubbed.TraceID,
		&scrubbed.RetryAfter, &scrubbed.Method, &scrubbed.Path} {
		if redacted := RedactTokens(ctx, *field); redacted != *field {
			*field, changed = redacted, true
		}
	}
	if body, bodyChanged := redactJSON(ctx, e.Body); bodyChanged {
		object, _ := body.(map[string]any)
		scrubbed.Body, changed = object, true
	}
	if !changed {
		return e
	}
	return &scrubbed
}

// redactJSON scrubs the strings and object keys of a decoded JSON value into a
// copy, never editing the value it was given.
func redactJSON(ctx context.Context, value any) (any, bool) {
	switch v := value.(type) {
	case string:
		redacted := RedactTokens(ctx, v)
		return redacted, redacted != v
	case []any:
		out, changed := make([]any, len(v)), false
		for i, item := range v {
			var itemChanged bool
			out[i], itemChanged = redactJSON(ctx, item)
			changed = changed || itemChanged
		}
		return out, changed
	case map[string]any:
		if v == nil {
			return v, false
		}
		out, changed := make(map[string]any, len(v)), false
		for key, item := range v {
			scrubbedItem, itemChanged := redactJSON(ctx, item)
			redactedKey := RedactTokens(ctx, key)
			out[redactedKey] = scrubbedItem
			changed = changed || itemChanged || redactedKey != key
		}
		return out, changed
	default:
		return value, false
	}
}
