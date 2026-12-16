// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

type metadataRequest struct{ Sandbox, Path string }

type metadataGuestError struct {
	status int
	cause  error
}

func (e *metadataGuestError) Error() string { return e.cause.Error() }
func (e *metadataGuestError) Unwrap() error { return e.cause }

func metadata[T any](ctx context.Context, r *Runtime, target metadataRequest) (T, error) {
	var zero T
	refreshedToken, refreshedURL := false, false
	for {
		access, err := r.Credentials.Sandbox(ctx, target.Sandbox)
		if err != nil {
			return zero, err
		}
		daemon, err := r.Pool.Daemon(access)
		if err != nil {
			return zero, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.Path, nil)
		if err != nil {
			return zero, err
		}
		resp, err := daemon.Do(ctx, req, 64<<10, sandboxtools.DoOptions{})
		if err == nil {
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return zero, &metadataGuestError{status: resp.StatusCode, cause: fmt.Errorf("sandbox metadata returned HTTP %d", resp.StatusCode)}
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				if errors.Is(err, sandboxtools.ErrBodyLimit) {
					return zero, &metadataGuestError{status: resp.StatusCode, cause: err}
				}
				return zero, fmt.Errorf("read sandbox metadata: %w", err)
			}
			var out T
			if err := json.Unmarshal(body, &out); err != nil {
				return zero, &metadataGuestError{status: resp.StatusCode, cause: fmt.Errorf("decode sandbox metadata: %w", err)}
			}
			return out, nil
		}
		var outcome *sandboxtools.OutcomeError
		if !errors.As(err, &outcome) {
			return zero, err
		}
		switch {
		case outcome.Status == 401 && !refreshedToken:
			refreshedToken = true
			r.Credentials.InvalidateSandbox(target.Sandbox, access.Token)
		case !refreshedURL && (outcome.Status == 401 || outcome.Status == 404 || outcome.Code == "CONNECTION_FAILED"):
			refreshedURL = true
			changed, refreshErr := r.refreshRoute(ctx, target.Sandbox, access)
			if refreshErr != nil {
				return zero, refreshErr
			}
			if !changed {
				if outcome.Status == 401 {
					return zero, proxyTokenError()
				}
				return zero, err
			}
		default:
			return zero, err
		}
	}
}

func (r *Runtime) refreshRoute(ctx context.Context, id string, previous creds.SandboxAccess) (bool, error) {
	resolved, err := r.Resolve(ctx, id)
	if err != nil {
		return false, err
	}
	if value(resolved.Detail.ToolboxProxyUrl) == value(previous.Detail.ToolboxProxyUrl) {
		return false, nil
	}
	r.forgetSandbox(id, resolved.Detail.Id)
	if previous.Detail.Id != resolved.Detail.Id {
		r.forgetSandboxMetadata(previous.Detail.Id)
	}
	return true, nil
}
