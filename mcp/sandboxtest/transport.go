// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

// ErrInvalidRequest identifies an invalid daemon-relative request or byte limit.
var ErrInvalidRequest = errors.New("invalid fake daemon request")

// Do sends a daemon-relative request under ctx and caps response reads. It
// leaves req's URL and headers as they were (sending reads its body, as any
// transport does), refuses redirects, and returns ErrBodyLimit only when the
// body actually exceeds limit (including a zero limit). A negative limit is
// invalid.
// The four arguments implement the shared sandboxtools.Daemon interface.
func (d *Daemon) Do(
	ctx context.Context, req *http.Request, limit int64, opts sandboxtools.DoOptions,
) (*http.Response, error) {
	attempt, err := d.prepareRequest(ctx, req, limit, opts)
	if err != nil {
		return nil, err
	}
	attempt.URL.Scheme = "http"
	attempt.URL.Host = d.server.Listener.Addr().String()
	attempt.Host = ""
	attempt.RequestURI = ""
	// #nosec G704 -- The authority is this daemon's httptest listener; redirects are refused.
	response, err := d.client.Do(attempt)
	if err != nil {
		return nil, fmt.Errorf("fake daemon request: %w", err)
	}
	response.Body = sandboxtools.LimitBody(response.Body, limit)
	return response, nil
}

// The arguments mirror Do so both transports exercise identical request checks.
func (d *Daemon) prepareRequest(
	ctx context.Context, req *http.Request, limit int64, opts sandboxtools.DoOptions,
) (*http.Request, error) {
	if req == nil {
		return nil, fmt.Errorf("%w: nil request", ErrInvalidRequest)
	}
	if err := validateTarget(req, limit); err != nil {
		return nil, closeRejected(req, err)
	}
	if err := ctx.Err(); err != nil {
		code := "REQUEST_CANCELLED"
		if errors.Is(err, context.DeadlineExceeded) {
			code = "REQUEST_TIMEOUT"
		}
		outcome := &sandboxtools.OutcomeError{Code: code, Message: err.Error(), Delivery: sandboxtools.NotDelivered}
		return nil, closeRejected(req, errors.Join(outcome, err))
	}
	attempt := req.Clone(ctx)
	if attempt.Method == "" {
		attempt.Method = http.MethodGet
	}
	if opts.QueryAtSend != nil {
		// Sent now: a time budget in the query counts from here.
		attempt.URL.RawQuery = opts.QueryAtSend().Encode()
	}
	d.mu.Lock()
	d.requests = append(d.requests, Request{
		Method: attempt.Method, Path: req.URL.Path,
		Query: attempt.URL.Query(), Options: opts,
	})
	outcome := d.outcome
	d.mu.Unlock()
	if outcome != nil {
		if err := outcome(attempt); err != nil {
			// Preserve the configured value, not a pointer owned by the callback.
			snapshot := *err
			return nil, closeRejected(req, &snapshot)
		}
	}
	return attempt, nil
}

func validateTarget(req *http.Request, limit int64) error {
	if limit < 0 {
		return fmt.Errorf("%w: negative response limit", ErrInvalidRequest)
	}
	u := req.URL
	if u == nil || u.Scheme != "" || u.Host != "" || u.User != nil || u.Opaque != "" ||
		u.Fragment != "" || !strings.HasPrefix(u.Path, "/") || strings.HasPrefix(u.Path, "//") {
		return fmt.Errorf("%w: URL must contain only a root-relative path and query", ErrInvalidRequest)
	}
	return nil
}

func closeRejected(req *http.Request, err error) error {
	if req.Body != nil {
		if closeErr := req.Body.Close(); closeErr != nil {
			return errors.Join(err, fmt.Errorf("close rejected request: %w", closeErr))
		}
	}
	return err
}
