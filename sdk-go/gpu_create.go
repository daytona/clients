// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"time"
	"unicode/utf8"
)

// GPUType names a GPU type for CreateGPU. The type is open: any other type
// name converts to GPUType and is sent unchanged, so a type the platform adds
// later works before this SDK lists it.
type GPUType string

const (
	// GPUTypeGB10 is a whole NVIDIA DGX Spark (GB10), one GPU.
	GPUTypeGB10 GPUType = "gb10"
	// GPUTypeH100 is an NVIDIA H100.
	GPUTypeH100 GPUType = "h100"
)

// CreateGPUOptions configures a GPU sandbox. Zero fields use platform
// defaults, and every field shared with CreateOptions behaves as it does
// there. GPU sandboxes are never persistent and run on fixed hardware, so
// there is no Persistent, CPUArch or CPUType, and Stop, Start and Pause
// do not apply to the sandbox. An option CreateGPU
// validates locally (the image, the wait, the lifecycle policy, resources,
// env, volumes, secrets, the network policy, GPU type names that are not
// valid UTF-8) returns ErrBadRequest before any request; the GPU types and
// count themselves are sent to the API, which validates them.
type CreateGPUOptions struct {
	// GPUType lists the GPU types to run on in order of preference: nil uses
	// the platform's default type, one entry is sent as a single type name,
	// and an empty non-nil slice is sent as []. The API checks the names and
	// answers ErrBadRequest with the valid ones.
	GPUType []GPUType
	// GPUCount is the number of GPUs to attach; zero sends the default 1. The
	// API owns the range.
	GPUCount int
	// Spot selects discounted interruptible capacity. A spot GPU sandbox is
	// deleted without notice when an on-demand GPU sandbox needs its GPUs;
	// SandboxInfo.SpotEvictedAt then records when. Not available with
	// GPUTypeGB10. False creates an on-demand sandbox, and the request carries
	// spot only when it is true.
	Spot bool
	// Name stamps labels["name"] and derives a stable idempotency key; empty omits it.
	Name string
	// Labels attaches metadata; a conflicting "name" label is rejected.
	Labels map[string]string
	// Ports requests port forwarding; nil omits it and an empty slice sends [].
	Ports []PortMapping
	// LifecyclePolicy selects automatic lifetime and idle actions; Stop and
	// Pause actions are refused, since a GPU sandbox is never persistent.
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
	// Volumes attaches volumes.
	Volumes []VolumeMount
	// Env sets environment variables; nil omits it and an empty map sends {}.
	Env map[string]string
	// Resources requests CPU cores and GiB capacity; zero axes use defaults.
	Resources *Resources
	// Secrets lists project secret names; nil omits it and an empty slice sends [].
	// It cannot accompany SecretAttachments.
	Secrets []string
	// SecretAttachments attaches project secrets with optional environment aliases.
	// Nil omits it and an empty slice sends []. It cannot accompany Secrets.
	SecretAttachments []SandboxSecretAttachment
	// User selects the default operating-system user.
	User string
	// NetworkPolicy configures egress policy; nil leaves the policy unspecified.
	NetworkPolicy *NetworkPolicySpec
	// ClearNetworkPolicy sends explicit null. It cannot accompany NetworkPolicy.
	ClearNetworkPolicy bool
}

// CreateGPU creates a GPU sandbox (POST /sandboxes/gpu) from a registered
// image name or img_ ID. Image cannot be blank or invalid UTF-8. Only the
// GPU type names' encoding is checked locally (valid UTF-8); the API
// validates the GPU types and count and returns ErrBadRequest with the valid
// values.
//
// GPUTypeGB10 takes a whole NVIDIA DGX Spark. The API currently refuses with
// ErrBadRequest a GB10 create whose GPUCount is not 1, whose GPUType lists
// GB10 beside another type, whose image was not imported from a registry, or
// that sets Env, Secrets, SecretAttachments, User, Ports or Volumes. A Spark
// runs one sandbox at a time: when every Spark in the region holds one, the
// create returns ErrServiceUnavailable, which is retryable.
//
// A Spot create never waits for GPU capacity: when no GPU machine in the
// region can take it now, it returns ErrServiceUnavailable. The API returns
// ErrForbidden when spot GPU sandboxes are not available for the
// organization's GPU limit, and ErrInsufficientBalance when no balance or
// credit covers spot GPU usage.
//
// The returned handle's Info().Class stays empty until a read of the sandbox
// reports it (Refresh, or a read made by the wait): the class can depend on the
// type the API picked (a GB10 sandbox is expected to report
// SandboxClassLinux). A
// waiting Fork reads it first, as it does for any handle whose class is not
// known.
//
// Creating GPU sandboxes requires GPU access enabled for the organization;
// otherwise the API returns ErrFeatureNotEnabled. While its GPU access is
// under review the API returns ErrGPUAccessUnderReview, and without a paid
// balance that covers GPU usage ErrInsufficientBalance. The wait, the returned
// handle and uncertain-request errors behave as on Create.
func (c *Client) CreateGPU(ctx context.Context, image string, opts *CreateGPUOptions) (*Sandbox, error) {
	if err := c.ensureOpen(); err != nil {
		return nil, err
	}
	if createTrim(image) == "" {
		return nil, badRequest("image must be a non-empty string")
	}
	if !utf8.ValidString(image) {
		return nil, badRequest("image must be valid UTF-8")
	}
	options := CreateGPUOptions{}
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
	ephemeral := false
	if err = lifecyclePolicyClassSupport(options.LifecyclePolicy, SandboxInfo{
		Class: SandboxClassGPU, RawClass: string(SandboxClassGPU), Persistent: &ephemeral,
	}); err != nil {
		return nil, err
	}
	gpuType, err := gpuTypeWire(options.GPUType)
	if err != nil {
		return nil, err
	}
	if err = prepareCreateAttachments(&prepared.body, &CreateOptions{
		Env: options.Env, Volumes: options.Volumes, Secrets: options.Secrets,
		SecretAttachments: options.SecretAttachments,
		NetworkPolicy:     options.NetworkPolicy, ClearNetworkPolicy: options.ClearNetworkPolicy,
	}); err != nil {
		return nil, err
	}
	if err = prepareLinuxResources(&prepared.body, options.Resources); err != nil {
		return nil, err
	}
	gpuCount := options.GPUCount
	if gpuCount == 0 {
		gpuCount = 1
	}
	// No class: it depends on the type the API picked, so the handle reads it.
	prepared.path, prepared.ephemeral = "/sandboxes/gpu", true
	prepared.body.Image = createTrim(image)
	prepared.body.User = options.User
	prepared.body.GPU = &gpuCount
	prepared.body.GPUType = gpuType
	if options.Spot {
		// Sent only when true: on-demand is the default.
		spot := true
		prepared.body.Spot = &spot
	}
	return c.submitCreate(ctx, prepared)
}

// gpuTypeWire is the contract's GpuTypeSelector: one type name, or several in
// preference order. Open: any name is sent unchanged.
// A nil list omits the field (a nil result).
func gpuTypeWire(types []GPUType) (selector any, err error) {
	if types == nil {
		return selector, err
	}
	names := make([]string, len(types))
	for index, name := range types {
		if !utf8.ValidString(string(name)) {
			return nil, badRequest("GPUType entries must be valid UTF-8")
		}
		names[index] = string(name)
	}
	if len(names) == 1 {
		return names[0], nil
	}
	return names, nil
}
