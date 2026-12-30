// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// MacOSResources sizes a macOS sandbox. Zero axes use the Mac model's defaults,
// except disk for a captured image, which defaults to the image's disk size.
// Memory and disk are integer MiB, at most 2147483647.
type MacOSResources struct {
	// CPU is physical cores, at least 4 and at most 2147483647 when set.
	CPU int
	// MemoryMiB is memory in MiB, at least 4096 when set.
	MemoryMiB int64
	// DiskMiB is disk capacity in MiB, at least 81920 when set. For a captured
	// image, zero uses its disk size; the API rejects a smaller explicit size.
	DiskMiB int64
	// Deprecated: GiB; use MemoryMiB.
	MemoryGiB float64
	// Deprecated: GiB; use DiskMiB.
	DiskGiB float64
}

// CreateMacOSOptions configures a macOS sandbox. Nil and zero fields select
// defaults. Invalid options return ErrBadRequest before any request.
type CreateMacOSOptions struct {
	// Name stamps labels["name"] and derives a stable idempotency key.
	Name string
	// Labels attaches metadata; a conflicting "name" label is rejected.
	Labels map[string]string
	// Ports requests port forwarding; nil omits it.
	Ports []PortMapping
	// LifecyclePolicy selects automatic lifetime and idle actions.
	LifecyclePolicy *LifecyclePolicyOptions
	// Region selects this create's region. Whitespace-only values and
	// case-insensitive "local" with surrounding whitespace use the default.
	Region string
	// Wait defaults to 60 seconds; NoWait skips waiting, WaitForever is unbounded.
	// Positive durations must be whole seconds.
	Wait time.Duration
	// CreateTimeout is the server provisioning budget; nil uses its default,
	// zero is explicit, and WaitForever selects the server maximum.
	// The server default is the organization's default queue timeout when one
	// is set, otherwise one day: a create waits that long for capacity
	// before it fails with *QueueTimeoutError. A short budget fails fast.
	CreateTimeout *time.Duration
	// IdempotencyKey identifies a retry; empty derives a named or random key.
	IdempotencyKey string
	// Volumes attaches disk volumes; the API refuses these with Persistent true.
	Volumes []VolumeMount
	// Env sets environment variables; nil omits it and an empty map sends {}.
	// Any code in the sandbox can read them: pass credentials for HTTPS APIs as
	// Secrets instead, which reach only HTTPS requests to each secret's allowed
	// domains and never enter the sandbox.
	Env map[string]string
	// Secrets attaches project secret names; nil omits it and an empty slice sends [].
	// It cannot accompany SecretAttachments.
	Secrets []string
	// SecretAttachments attaches project secrets with optional environment aliases.
	// Nil omits it and an empty slice sends []. It cannot accompany Secrets.
	SecretAttachments []SandboxSecretAttachment
	// Resources sizes the sandbox; nil uses the defaults described by MacOSResources.
	Resources *MacOSResources
	// Desktop sets the display size, which persists across stop/start and pause/resume.
	// An explicit size requires MacReservationFeatureDesktopResolution.
	// Leave Desktop nil to use 1280x800 on any Mac.
	Desktop *MacOSDesktopConfig
	// Persistent retains disk across stop/start and memory across pause/resume.
	Persistent *bool
	// Reservation selects a reservation ID or "new"; empty uses a fitting reservation.
	// With TransparentTCP enabled or an image that received stand-in addresses,
	// use an existing reservation. Neither "new" nor auto-reserve is available.
	Reservation string
	// AutoRenew applies only when Reservation is "new"; nil uses the account default.
	AutoRenew *bool
	// Model is the ID of the Mac model to buy (MacModels().List; case and
	// surrounding spaces are ignored), only when Reservation is "new". Empty
	// omits it, which buys the cheapest available model that fits (Go's zero
	// value; Python and TypeScript refuse a blank model, which the API refuses
	// as not a model ID). A non-empty blank one is ErrBadRequest. The API
	// returns
	// ErrBadRequest when the sandbox cannot fit it and ErrNoMacAvailable when
	// it is unavailable.
	Model string
	// CACertificates lists CA certificates to trust for TLS in the sandbox,
	// each one PEM-encoded X.509 certificate, at most 4. Processes the
	// sandbox's daemon starts trust them through the usual CA bundle
	// environment variables (SSL_CERT_FILE, REQUESTS_CA_BUNDLE,
	// NODE_EXTRA_CA_CERTS and others), and the platform's egress proxy trusts
	// them for this sandbox's upstream connections; apps that use the macOS
	// system trust store do not. Nil omits it and an empty slice sends [].
	// The API validates the certificates.
	CACertificates []string
	// NetworkPolicy configures egress policy; nil leaves the policy unspecified.
	NetworkPolicy *NetworkPolicySpec
	// ClearNetworkPolicy sends explicit null. It cannot accompany NetworkPolicy.
	ClearNetworkPolicy bool
}
