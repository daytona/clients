// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// ProjectLifecyclePolicy contains stored defaults and resolved policies.
type ProjectLifecyclePolicy struct {
	// Defaults contains the project's stored lifecycle defaults.
	Defaults ProjectLifecycleDefaults
	// Effective contains the resolved policies for each sandbox class.
	Effective EffectiveLifecyclePolicies
}

// ProjectLifecycleDefaults contains defaults for each persistence mode.
type ProjectLifecycleDefaults struct {
	// Ephemeral contains defaults for ephemeral Linux sandboxes.
	Ephemeral EphemeralLifecycleDefaults
	// Persistent contains defaults for persistent Linux sandboxes.
	Persistent PersistentLifecycleDefaults
}

// EphemeralLifecycleDefaults contains nullable lifetime and inactivity budgets.
// Nil Timeout inherits the platform lifetime; nil IdleTimeout disables cleanup.
// When used in a project update, budgets must be whole seconds; no sentinels apply.
type EphemeralLifecycleDefaults struct {
	// Timeout is the maximum lifetime, or nil to inherit.
	Timeout *time.Duration
	// IdleTimeout is the inactivity budget, or nil to disable it.
	IdleTimeout *time.Duration
}

// PersistentLifecycleDefaults contains stored persistent Linux defaults.
type PersistentLifecycleDefaults struct {
	// Timeout is the maximum lifetime, or nil to inherit.
	Timeout *time.Duration
	// OnTimeout is the lifetime action; empty means unset.
	OnTimeout LifecycleAction
	// IdleTimeout is the inactivity budget, or nil to disable it.
	IdleTimeout *time.Duration
	// OnIdleTimeout is the inactivity action; empty means unset.
	OnIdleTimeout LifecycleAction
	// WakeOnRequest allows incoming authenticated requests to wake the sandbox.
	WakeOnRequest bool
}

// EffectiveLifecyclePolicies contains resolved policies by class.
type EffectiveLifecyclePolicies struct {
	// Linux contains the resolved Linux policies.
	Linux EffectiveClassLifecyclePolicies
	// MacOS contains platform defaults; macOS creates do not use project defaults.
	MacOS EffectiveClassLifecyclePolicies
}

// EffectiveClassLifecyclePolicies contains policies by persistence mode.
type EffectiveClassLifecyclePolicies struct {
	// Ephemeral is the resolved ephemeral policy.
	Ephemeral EffectiveLifecyclePolicy
	// Persistent is the resolved persistent policy.
	Persistent EffectiveLifecyclePolicy
}

// EffectiveLifecyclePolicy is a resolved lifetime and inactivity policy.
type EffectiveLifecyclePolicy struct {
	// Timeout is the resolved maximum lifetime, or nil when absent.
	Timeout *time.Duration
	// OnTimeout is the lifetime action; empty means absent.
	OnTimeout LifecycleAction
	// TimeoutSource is the normalized origin of Timeout.
	TimeoutSource TimeoutSource
	// RawTimeoutSource preserves the server's origin string.
	RawTimeoutSource string
	// TimeoutCapped reports whether a higher requested timeout was capped.
	TimeoutCapped bool
	// IdleTimeout is the resolved inactivity budget, or nil when absent.
	IdleTimeout *time.Duration
	// OnIdleTimeout is the inactivity action; empty means absent.
	OnIdleTimeout LifecycleAction
	// WakeOnRequest allows incoming authenticated requests to wake the sandbox.
	WakeOnRequest bool
}

// TimeoutSource identifies the origin of an effective lifetime budget.
type TimeoutSource string

const (
	// TimeoutSourceUnknown identifies an unrecognized server value.
	TimeoutSourceUnknown TimeoutSource = "unknown"
	// TimeoutSourceProject identifies a project default.
	TimeoutSourceProject TimeoutSource = "project"
	// TimeoutSourcePlatform identifies a platform default.
	TimeoutSourcePlatform TimeoutSource = "platform"
	// TimeoutSourceNone means no lifetime budget applies.
	TimeoutSourceNone TimeoutSource = "none"
)

// ProjectLifecyclePolicyUpdate patches whole blocks, never individual fields.
// A nil block keeps it; ClearEphemeral/ClearPersistent sends null to clear it;
// a non-nil block replaces it, leaving fields not supplied in that block unset.
type ProjectLifecyclePolicyUpdate struct {
	// Ephemeral replaces the ephemeral block when non-nil.
	Ephemeral *EphemeralLifecycleDefaults
	// ClearEphemeral clears the block; cannot accompany Ephemeral.
	ClearEphemeral bool
	// Persistent replaces the persistent block when non-nil.
	Persistent *PersistentLifecycleDefaultsUpdate
	// ClearPersistent clears the block; cannot accompany Persistent.
	ClearPersistent bool
}

// PersistentLifecycleDefaultsUpdate replaces a persistent-defaults block.
// Nil durations, empty actions and nil WakeOnRequest leave those fields unset,
// not preserved. Durations must be whole seconds; no duration sentinels apply.
type PersistentLifecycleDefaultsUpdate struct {
	// Timeout is the maximum lifetime; nil inherits the platform default.
	Timeout *time.Duration
	// OnTimeout is stop, pause or delete; empty leaves it unset.
	OnTimeout LifecycleAction
	// IdleTimeout is the inactivity budget; nil disables it.
	IdleTimeout *time.Duration
	// OnIdleTimeout is stop, pause or delete; empty leaves it unset.
	OnIdleTimeout LifecycleAction
	// WakeOnRequest sets wake behavior, including an explicit false.
	WakeOnRequest *bool
}
