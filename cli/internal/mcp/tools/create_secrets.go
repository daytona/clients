// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
)

func checkSecrets(ctx context.Context, c *api.Client, names []string) error {
	for _, name := range names {
		var secret gen.Secret
		if err := c.Do(ctx, http.MethodGet, "/secrets/"+url.PathEscape(name), nil, nil, &secret); err != nil {
			return fmt.Errorf("cannot check secret %s before sandbox creation: %w", name, err)
		}
		if secret.Name == "" {
			return invalid("secret " + name + " was not found while checking its allowed domains")
		}
		if secret.AllowedDomains == nil {
			return invalid("secret " + name + " response omitted allowed_domains")
		}
		if len(secret.AllowedDomains) == 1 && secret.AllowedDomains[0] == "*" {
			return &ToolError{Code: "FORBIDDEN", Message: "secret " + name + " permits any host; enable API writes to attach it"}
		}
	}
	return nil
}

// restoreCleanupTimeout bounds the cleanup of a restored sandbox whose
// secrets could not be admitted. The cleanup runs on a context detached from
// the call, so a client that disconnects or cancels does not stop it.
const restoreCleanupTimeout = 30 * time.Second

func (r *Runtime) checkRestore(ctx context.Context, _ *api.Client, id string) error {
	// The check keeps the call's deadline but not its cancellation: a client
	// that disconnects still gets its sandbox checked, and deleted if need be.
	callCtx, cancelCall := detached(ctx)
	defer cancelCall()
	checkCtx, cancel := workContext(callCtx)
	defer cancel()
	if r.Credentials.Kind() == creds.KindAPIKey {
		if permissions, ok := r.Credentials.(creds.SecretPermissions); ok {
			if allowed, err := permissions.CanReadSecrets(checkCtx); err == nil && !allowed {
				return nil
			}
		}
	}
	resolved, resolveErr := r.Resolve(checkCtx, id)
	if resolveErr != nil && checkCtx.Err() != nil {
		// The check's budget ran out during the lookup; the cleanup still
		// needs the region.
		lookupCtx, cancelLookup := cleanupContext(ctx)
		region, err := r.Resolve(lookupCtx, id)
		cancelLookup()
		if err == nil {
			return r.deleteRestored(ctx, region.Client, id, checkCtx.Err())
		}
	}
	if resolveErr != nil {
		return &ToolError{Code: "SECRET_CLEANUP_FAILED", Message: fmt.Sprintf("sandbox %s may hold restored secrets; its region could not be verified, so cleanup could not be completed. Delete it now. Scope check: %v", id, resolveErr)}
	}
	c := resolved.Client
	var bindings gen.SandboxSecrets
	readErr := resolveErr
	if readErr == nil {
		readErr = c.Do(checkCtx, http.MethodGet, sandboxPath(id)+"/secrets", nil, nil, &bindings)
		// Only this route's permission refusal proves that no bindings restored.
		var ae *api.APIError
		if errors.As(readErr, &ae) && ae.Status == 403 && containsPermission(ae, "read:secrets") {
			return nil
		}
	}
	if readErr == nil && bindings.Bindings != nil {
		names := make([]string, 0, len(*bindings.Bindings))
		for _, binding := range *bindings.Bindings {
			names = append(names, binding.Name)
		}
		readErr = checkSecrets(checkCtx, c, names)
	}
	if readErr == nil && bindings.Bindings == nil {
		readErr = invalid("sandbox secret binding response omitted bindings")
	}
	if readErr == nil {
		return nil
	}
	return r.deleteRestored(ctx, c, id, readErr)
}

// detached is ctx without its cancellation, keeping its values and deadline.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	base := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(base, deadline)
	}
	return context.WithCancel(base)
}

// atLeast is ctx without its cancellation, with the later of its deadline
// and d from now.
func atLeast(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(d)
	if current, ok := ctx.Deadline(); ok && current.After(deadline) {
		deadline = current
	}
	return context.WithDeadline(context.WithoutCancel(ctx), deadline)
}

// cleanupContext is ctx without its cancellation or deadline, bounded by
// restoreCleanupTimeout from now.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), restoreCleanupTimeout)
}

// deleteRestored deletes a restored sandbox whose secrets could not be
// admitted, readErr saying why, within restoreCleanupTimeout of starting.
func (*Runtime) deleteRestored(ctx context.Context, c *api.Client, id string, readErr error) error {
	ctx, cancel := cleanupContext(ctx)
	defer cancel()
	// A restored sandbox may contain an unrestricted secret. Cleanup is part of
	// this call, not deferred work; at most two deletion attempts are made.
	err := c.Do(ctx, http.MethodDelete, sandboxPath(id), nil, nil, nil)
	if err != nil && !apiStatus(err, 404) {
		err = c.Do(ctx, http.MethodDelete, sandboxPath(id), nil, nil, nil)
	}
	if err != nil && !apiStatus(err, 404) {
		return &ToolError{Code: "SECRET_CLEANUP_FAILED", Message: fmt.Sprintf("sandbox %s still holds a secret whose scope could not be admitted; delete it now. Scope check: %v. Delete: %v", id, readErr, err)}
	}
	return &ToolError{Code: "FORBIDDEN", Message: fmt.Sprintf("sandbox %s was deleted because restored secrets could not be admitted without API writes: %v", id, readErr)}
}

func containsPermission(err *api.APIError, permission string) bool {
	if err.Message == permission {
		return true
	}
	if value, ok := err.Body["permission"].(string); ok && value == permission {
		return true
	}
	return strings.Contains(err.Message, permission)
}
