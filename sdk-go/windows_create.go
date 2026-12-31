// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"time"
	"unicode/utf8"
)

// CreateWindowsOptions configures a Windows sandbox. Zero fields use platform
// defaults, and every field shared with CreateOptions behaves as it does there.
// Invalid options return ErrBadRequest before any request.
type CreateWindowsOptions struct {
	// Name stamps labels["name"] and derives a stable idempotency key; empty omits it.
	Name string
	// Labels attaches metadata; a conflicting "name" label is rejected.
	Labels map[string]string
	// Ports requests port forwarding; nil omits it and an empty slice sends [].
	Ports []PortMapping
	// LifecyclePolicy selects automatic lifetime and idle actions. Stop and
	// Pause need Persistent, and the API accepts Pause only where Windows pause
	// is enabled for the organization. WakeOnRequest is Linux only.
	LifecyclePolicy *LifecyclePolicyOptions
	// Region selects this create's region; blank or "local" uses the default.
	Region string
	// Wait defaults to 60 seconds; NoWait returns at acceptance, WaitForever is unbounded.
	// Positive durations must be whole seconds, matching the server hold.
	Wait time.Duration
	// CreateTimeout is the server provisioning budget; nil uses its default,
	// zero is sent explicitly, and WaitForever selects the server maximum.
	CreateTimeout *time.Duration
	// IdempotencyKey identifies a retry with identical options; empty derives
	// a named or random key.
	IdempotencyKey string
	// Env sets environment variables; nil omits it and an empty map sends {}.
	// Any code in the sandbox can read them: pass credentials for HTTPS APIs as
	// Secrets instead, which reach only HTTPS requests to each secret's allowed
	// domains and never enter the sandbox.
	Env map[string]string
	// Resources requests CPU cores and MiB capacity; zero axes use defaults.
	// CPUMax is at most 16 cores, which is also the default; the API, not the
	// SDK, refuses a larger one.
	Resources *Resources
	// Secrets lists project secret names; nil omits it and an empty slice sends [].
	// It cannot accompany SecretAttachments.
	Secrets []string
	// SecretAttachments attaches project secrets with optional environment aliases.
	// Nil omits it and an empty slice sends []. It cannot accompany Secrets.
	SecretAttachments []SandboxSecretAttachment
	// Persistent retains the disk across stop/start; nil uses the server default (false).
	Persistent *bool
	// Spot requests interruptible capacity; nil uses the server default (false).
	Spot *bool
	// NetworkPolicy configures egress policy; nil leaves the policy unspecified.
	// The API refuses OutboundProxy and PassthroughDomains with ErrBadRequest.
	// While domain rules are not available on Windows sandboxes, it also refuses
	// AllowDomains, and any policy together with secrets.
	NetworkPolicy *NetworkPolicySpec
	// ClearNetworkPolicy sends explicit null. It cannot accompany NetworkPolicy.
	ClearNetworkPolicy bool
}

// CreateWindows creates a Windows sandbox (POST /sandboxes/windows) from a
// Windows image name or img_ ID. Image cannot be blank or invalid UTF-8.
//
// Creating Windows sandboxes requires Windows access enabled for the
// organization; otherwise the API returns ErrFeatureNotEnabled. An operation a
// Windows sandbox does not support returns ErrNotSupportedForClass. The wait,
// the returned handle and uncertain-request errors behave as on Create, and so
// do queueing, CreateTimeout and *QueueTimeoutError.
// Capacity refusals retry as on Create, with the same body and key;
// refused attempts and retry pauses reduce readiness. NoWait disables retries.
func (c *Client) CreateWindows(ctx context.Context, image string, opts *CreateWindowsOptions) (*Sandbox, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if createTrim(image) == "" {
		return nil, badRequest("image must be a non-empty string")
	}
	if !utf8.ValidString(image) {
		return nil, badRequest("image must be valid UTF-8")
	}
	options := CreateWindowsOptions{}
	if opts != nil {
		options = *opts
	}
	prepared, err := prepareCreateCommon(CreateFromSnapshotOptions{
		Name: options.Name, Labels: options.Labels, Ports: options.Ports,
		LifecyclePolicy: options.LifecyclePolicy, Region: options.Region,
		Wait: options.Wait, CreateTimeout: options.CreateTimeout, IdempotencyKey: options.IdempotencyKey,
	})
	if err != nil {
		return nil, err
	}
	persistent := options.Persistent != nil && *options.Persistent
	if err = lifecyclePolicyClassSupport(options.LifecyclePolicy, SandboxInfo{
		Class: SandboxClassWindows, Persistent: &persistent,
	}); err != nil {
		return nil, err
	}
	if err = prepareCreateAttachments(&prepared.body, &CreateOptions{
		Env: options.Env, Secrets: options.Secrets, SecretAttachments: options.SecretAttachments,
		NetworkPolicy: options.NetworkPolicy, ClearNetworkPolicy: options.ClearNetworkPolicy,
	}); err != nil {
		return nil, err
	}
	if err = prepareLinuxResources(&prepared.body, options.Resources); err != nil {
		return nil, err
	}
	prepared.path, prepared.class = "/sandboxes/windows", SandboxClassWindows
	prepared.body.Image = createTrim(image)
	prepared.body.Persistent = clonePointer(options.Persistent)
	prepared.body.Spot = clonePointer(options.Spot)
	return c.submitCreate(ctx, prepared)
}
