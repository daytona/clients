// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"net/http"
	"time"
)

// GetProjectLifecyclePolicy reads project defaults and effective policies.
// It needs WithJWTToken (login-session) authentication. API-key refusals are
// returned unchanged from the server. Empty projectID uses WithProjectID or
// DAYTONA_PROJECT_ID; without either, it returns ErrBadRequest before a request.
func (c *Client) GetProjectLifecyclePolicy(ctx context.Context, projectID string) (*ProjectLifecyclePolicy, error) {
	return c.projectLifecycleRequest(ctx, projectID, apiRequest{})
}

// UpdateProjectLifecyclePolicy patches project defaults and returns the result.
// Authentication and projectID behave as on GetProjectLifecyclePolicy.
// Nil options send an empty patch. Omitted blocks stay unchanged, clear flags
// clear blocks, and supplied blocks replace their entire previous contents.
func (c *Client) UpdateProjectLifecyclePolicy(
	ctx context.Context, projectID string, opts *ProjectLifecyclePolicyUpdate,
) (*ProjectLifecyclePolicy, error) {
	body, err := projectLifecycleBody(opts)
	if err != nil {
		return nil, err
	}
	return c.projectLifecycleRequest(ctx, projectID, apiRequest{Method: http.MethodPatch, Body: body})
}

func (c *Client) projectLifecycleRequest(
	ctx context.Context, projectID string, request apiRequest,
) (*ProjectLifecyclePolicy, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if projectID == "" && c.config.projectID != nil {
		projectID = *c.config.projectID
	}
	segment, err := pathSegment(projectID)
	if err != nil {
		return nil, badRequest("projectID must identify a project; configure WithProjectID or supply projectID")
	}
	var raw json.RawMessage
	request.Path, request.Result = "/projects/"+segment+"/lifecycle-policy", &raw
	scoped := c.api().transport
	if c.config.jwtToken != nil {
		// These user-JWT routes must not exchange the login session for a
		// project token, including when projectID selects a different project.
		scoped.auth = staticCredential(*c.config.jwtToken)
	}
	if requestErr := scoped.do(ctx, request); requestErr != nil {
		return nil, requestErr
	}
	return parseProjectLifecyclePolicy(raw)
}

type projectLifecycleDefaultsWire struct {
	TimeoutSeconds     *int64          `json:"timeout_seconds,omitempty"`
	OnTimeout          LifecycleAction `json:"on_timeout,omitempty"`
	IdleTimeoutSeconds *int64          `json:"idle_timeout_seconds,omitempty"`
	OnIdleTimeout      LifecycleAction `json:"on_idle_timeout,omitempty"`
	WakeOnRequest      *bool           `json:"wake_on_request,omitempty"`
}

func projectLifecycleBody(opts *ProjectLifecyclePolicyUpdate) (map[string]*projectLifecycleDefaultsWire, error) {
	body := make(map[string]*projectLifecycleDefaultsWire, 2)
	if opts == nil {
		return body, nil
	}
	if (opts.ClearEphemeral && opts.Ephemeral != nil) || (opts.ClearPersistent && opts.Persistent != nil) {
		return nil, badRequest("a lifecycle defaults block cannot be both replaced and cleared")
	}
	if opts.ClearEphemeral {
		body["ephemeral"] = nil
	}
	if opts.ClearPersistent {
		body["persistent"] = nil
	}
	if opts.Ephemeral != nil {
		wire, err := projectLifecycleBudgets(*opts.Ephemeral)
		if err != nil {
			return nil, err
		}
		body["ephemeral"] = &wire
	}
	if opts.Persistent != nil {
		input := opts.Persistent
		wire, err := projectLifecycleBudgets(EphemeralLifecycleDefaults{
			Timeout: input.Timeout, IdleTimeout: input.IdleTimeout,
		})
		if err != nil {
			return nil, err
		}
		for _, action := range []LifecycleAction{input.OnTimeout, input.OnIdleTimeout} {
			switch action {
			case "", LifecycleActionStop, LifecycleActionPause, LifecycleActionDelete:
			default:
				return nil, badRequest("project lifecycle action must be stop, pause or delete")
			}
		}
		wire.OnTimeout, wire.OnIdleTimeout = input.OnTimeout, input.OnIdleTimeout
		wire.WakeOnRequest = clonePointer(input.WakeOnRequest)
		body["persistent"] = &wire
	}
	return body, nil
}

func projectLifecycleBudgets(input EphemeralLifecycleDefaults) (projectLifecycleDefaultsWire, error) {
	var result projectLifecycleDefaultsWire
	for _, entry := range []struct {
		name   string
		value  *time.Duration
		target **int64
	}{
		{"Timeout", input.Timeout, &result.TimeoutSeconds},
		{"IdleTimeout", input.IdleTimeout, &result.IdleTimeoutSeconds},
	} {
		if entry.value == nil {
			continue
		}
		if *entry.value < 0 {
			return result, badRequest("project lifecycle " + entry.name + " must not be negative")
		}
		if *entry.value%time.Second != 0 {
			return result, badRequest("project lifecycle " + entry.name + " must be whole seconds")
		}
		seconds := int64(*entry.value / time.Second)
		*entry.target = &seconds
	}
	return result, nil
}
