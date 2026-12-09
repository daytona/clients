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

func (r *Runtime) checkRestore(ctx context.Context, _ *api.Client, id string) error {
	checkCtx, cancel := workContext(ctx)
	defer cancel()
	if r.Credentials.Kind() == creds.KindAPIKey {
		if permissions, ok := r.Credentials.(creds.SecretPermissions); ok {
			if allowed, err := permissions.CanReadSecrets(checkCtx); err == nil && !allowed {
				return nil
			}
		}
	}
	resolved, resolveErr := r.Resolve(checkCtx, id)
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
