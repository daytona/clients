// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"
)

// CreateMacOS creates a macOS sandbox from an image name or ID. Image cannot be
// blank or invalid UTF-8. Wait and uncertain-request errors behave as on Create. macOS CPU and
// sizing minima are checked locally; reservation availability is decided by the API.
// Queueing, CreateTimeout (default the organization's default queue timeout
// when one is set, otherwise one day) and *QueueTimeoutError behave as on
// Create.
// Terminal states and a missing sandbox return *SandboxTerminalStateError and
// the accepted handle, as on Create. Other read failures and a spent wait budget
// return the handle with a nil error. Caller cancellation and deadline expiry remain errors.
// Capacity refusals retry as on Create, with the same body and key;
// refused attempts and retry pauses reduce readiness. NoWait disables retries.
func (c *Client) CreateMacOS(ctx context.Context, image string, opts *CreateMacOSOptions) (*Sandbox, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if createTrim(image) == "" {
		return nil, badRequest("image must be a non-empty string")
	}
	if !utf8.ValidString(image) {
		return nil, badRequest("image must be valid UTF-8")
	}
	options := CreateMacOSOptions{}
	if opts != nil {
		options = *opts
	}
	if err := checkMacOSPurchase(options); err != nil {
		return nil, err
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
		Class: SandboxClassMacOS, Persistent: &persistent,
	}); err != nil {
		return nil, err
	}
	if err = prepareCreateAttachments(&prepared.body, &CreateOptions{
		Env: options.Env, Volumes: options.Volumes, Secrets: options.Secrets,
		SecretAttachments: options.SecretAttachments,
		NetworkPolicy:     options.NetworkPolicy, ClearNetworkPolicy: options.ClearNetworkPolicy,
	}); err != nil {
		return nil, err
	}
	if err = prepareMacOSResources(&prepared.body, options.Resources); err != nil {
		return nil, err
	}
	if options.Desktop != nil {
		prepared.body.Desktop = &desktopWire{}
		if err = prepared.body.Desktop.setResolution(options.Desktop.Resolution, 1); err != nil {
			return nil, err
		}
	}
	prepared.path, prepared.class = "/sandboxes/macos", SandboxClassMacOS
	prepared.body.Image = createTrim(image)
	prepared.body.Persistent = clonePointer(options.Persistent)
	prepared.body.AutoRenew = clonePointer(options.AutoRenew)
	prepared.body.Reservation = options.Reservation
	prepared.body.Model = options.Model
	if options.CACertificates != nil {
		certificates := slices.Clone(options.CACertificates)
		prepared.body.CACertificates = &certificates
	}
	return c.submitCreate(ctx, prepared)
}

// checkMacOSPurchase refuses the purchase options a macOS create takes only
// with Reservation "new", and CA certificates outside the contract's bounds.
func checkMacOSPurchase(options CreateMacOSOptions) error {
	if options.AutoRenew != nil && options.Reservation != "new" {
		return badRequest("AutoRenew requires Reservation new")
	}
	if options.Model != "" && options.Reservation != "new" {
		return badRequest("Model requires Reservation new")
	}
	if !utf8.ValidString(options.Model) {
		return badRequest("Model must be valid UTF-8")
	}
	// Empty is omitted (the zero value); a blank one names no model.
	if options.Model != "" && strings.TrimFunc(options.Model, isPythonSpace) == "" {
		return badRequest("Model must not be blank")
	}
	return checkCACertificates(options.CACertificates)
}

// checkCACertificates holds the list to the contract's bounds (at most 4
// certificates of at most 16384 characters); the API parses the PEM itself.
func checkCACertificates(certificates []string) error {
	if len(certificates) > 4 {
		return badRequest("CACertificates takes at most 4 certificates")
	}
	for _, certificate := range certificates {
		if !utf8.ValidString(certificate) {
			return badRequest("CACertificates must be valid UTF-8")
		}
		if utf8.RuneCountInString(certificate) > 16384 {
			return badRequest("each of CACertificates must be at most 16384 characters")
		}
	}
	return nil
}
