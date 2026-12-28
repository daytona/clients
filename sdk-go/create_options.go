// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// CreateOptions configures a Linux sandbox. Zero fields use platform defaults.
// Invalid options return ErrBadRequest before any request.
type CreateOptions struct {
	// Name stamps labels["name"] and derives a stable idempotency key; empty omits it.
	Name string
	// Labels attaches metadata; a conflicting "name" label is rejected.
	Labels map[string]string
	// Ports requests port forwarding; nil omits it and an empty slice sends [].
	Ports []PortMapping
	// LifecyclePolicy selects automatic lifetime and idle actions.
	LifecyclePolicy *LifecyclePolicyOptions
	// Region selects this create's region; blank or "local" uses the default.
	Region string
	// Wait defaults to 60 seconds; NoWait returns at acceptance, WaitForever is unbounded.
	// Refused attempts and retry pauses reduce readiness; positive values must be whole seconds.
	Wait time.Duration
	// CreateTimeout is the server provisioning budget; nil uses its default,
	// zero is sent explicitly, and WaitForever selects the server maximum.
	// The server default is one day where the server keeps timed-out creates or
	// converts the image on the Mac first, otherwise one hour: a create waits that
	// long for capacity
	// before it fails with *QueueTimeoutError. A short budget fails fast.
	CreateTimeout *time.Duration
	// IdempotencyKey identifies a retry with identical options. Empty derives
	// a key from Name or generates a random UUID. The key is sent as the
	// Idempotency-Key header; a key over 256 bytes returns ErrBadRequest.
	IdempotencyKey string
	// Volumes attaches volumes. Mount-path restrictions are enforced by the API.
	Volumes []VolumeMount
	// Env sets environment variables; nil omits it and an empty map sends {}.
	// Any code in the sandbox can read them: pass credentials for HTTPS APIs as
	// Secrets instead, which reach only HTTPS requests to each secret's allowed
	// domains and never enter the sandbox.
	Env map[string]string
	// Resources requests CPU cores and MiB capacity; zero axes use defaults.
	Resources *Resources
	// CPUArch selects "amd64" or "arm64"; empty uses the platform default.
	CPUArch CPUArch
	// CPUType is an optional platform CPU selector.
	CPUType string
	// Secrets lists project secret names; nil omits it and an empty slice sends [].
	// It cannot accompany SecretAttachments.
	Secrets []string
	// SecretAttachments attaches project secrets with optional environment aliases.
	// Nil omits it and an empty slice sends []. It cannot accompany Secrets.
	SecretAttachments []SandboxSecretAttachment
	// Spot selects interruptible capacity; nil uses the platform default.
	Spot *bool
	// Persistent preserves disk across Stop/Start and enables Pause/Resume,
	// which also preserve memory and processes. Nil uses the default false.
	// Linux Stop, Start, Pause, Resume and Fork require persistence.
	// Volumes are accepted, but attached volumes prevent Pause and Fork.
	// Persistent Linux defaults to pausing after a 300-second lifetime.
	Persistent *bool
	// KVM creates the sandbox with nested virtualization: it boots with
	// /dev/kvm, so it can run virtual machines of its own (an Android
	// emulator, a nested hypervisor). Nil uses the server default (false).
	// The organization must have kvm sandboxes enabled; otherwise the create
	// returns ErrFeatureNotEnabled (403 FEATURE_NOT_ENABLED). A kvm sandbox
	// cannot be persistent and cannot have volumes, project secrets, a
	// desktop or a network policy; the API refuses such a create with
	// ErrBadRequest. SandboxInfo.KVM reports the setting.
	KVM *bool
	// User selects the default operating-system user.
	User string
	// Desktop provisions a Linux desktop; nil omits it and a zero DesktopConfig
	// asks for the server's default, XFCE at 1280x720. Availability depends
	// on the deployment: see DesktopConfig. Resources.CPUMax / MemoryMaxMiB
	// (or their defaults) must be at least 1 core and 2048 MiB for XFCE, 2 cores
	// and 8192 MiB for GNOME; lower limits return ErrBadRequest.
	Desktop *DesktopConfig
	// NetworkPolicy configures egress policy; nil leaves the policy unspecified.
	NetworkPolicy *NetworkPolicySpec
	// ClearNetworkPolicy sends explicit null. It cannot accompany NetworkPolicy.
	ClearNetworkPolicy bool
}

// CreateFromSnapshotOptions configures a Linux sandbox restored from a snapshot.
// Resource sizing, environment, volumes, secrets and persistence come from the
// snapshot; persistence cannot be overridden.
type CreateFromSnapshotOptions struct {
	// Name stamps labels["name"] and derives a stable idempotency key.
	Name string
	// Labels attaches metadata; a conflicting "name" label is rejected.
	Labels map[string]string
	// Ports requests port forwarding; nil omits it.
	Ports []PortMapping
	// LifecyclePolicy selects automatic lifetime and idle actions.
	LifecyclePolicy *LifecyclePolicyOptions
	// Region selects this create's region; blank or "local" uses the default.
	Region string
	// Wait defaults to 60 seconds; NoWait skips waiting, WaitForever is unbounded.
	// Positive durations must be whole seconds.
	Wait time.Duration
	// CreateTimeout is the server provisioning budget; nil uses its default,
	// zero is explicit, and WaitForever selects the server maximum.
	// The server default is one day where the server keeps timed-out creates or
	// converts the image on the Mac first, otherwise one hour: a create waits that
	// long for capacity
	// before it fails with *QueueTimeoutError. A short budget fails fast.
	CreateTimeout *time.Duration
	// IdempotencyKey identifies a retry; empty derives a named or random key.
	IdempotencyKey string
}

// PortMapping requests forwarding of one sandbox port.
type PortMapping struct {
	// Port is in the range 1–65535.
	Port int
	// Protocol is "tcp" (the default) or "udp".
	Protocol string
}

// VolumeMount attaches a project volume to a sandbox.
type VolumeMount struct {
	// VolumeID is a non-blank volume identifier.
	VolumeID string
	// MountPath is a non-blank absolute path. The API rejects root, protected
	// system paths, control characters and paths containing a ".." component.
	MountPath string
	// Subpath selects a subtree within the volume; empty omits it.
	Subpath string
	// ReadOnly requests a read-only mount, supported only by bucket volumes.
	ReadOnly bool
}
