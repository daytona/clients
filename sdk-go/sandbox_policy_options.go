// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "time"

// LifecyclePolicyOptions changes the supplied expiry settings. Zero fields are
// omitted. Durations must be whole seconds, at most 2,147,483,647 seconds.
// On creation an armed idle expiry and its action must be supplied together.
type LifecyclePolicyOptions struct {
	// Timeout is the lifetime budget. Positive values re-anchor the deadline;
	// the lifetime timeout cannot be disabled.
	Timeout time.Duration
	// OnTimeout is the lifetime action. Delete works for every class; Stop
	// requires persistence and is unavailable for GPU sandboxes. Pause requires
	// persistent Linux. Unknown inherited persistence is checked by the API.
	OnTimeout LifecycleAction
	// IdleExpiry is the inactivity budget. NoTimeout clears the idle pair.
	// The server raises positive budgets below one minute to one minute.
	IdleExpiry time.Duration
	// OnIdleTimeout selects the inactivity action, with OnTimeout's restrictions.
	OnIdleTimeout LifecycleAction
	// WakeOnRequest lets authenticated toolbox, SSH and private-preview requests
	// start a stopped or resume a paused persistent Linux sandbox. Nil omits it; false disables it.
	// Snapshot restores inherit persistence, which is checked by the API.
	WakeOnRequest *bool
}

type lifecyclePolicyWire struct {
	TimeoutSeconds    *int64          `json:"timeout_seconds,omitempty"`
	OnTimeout         LifecycleAction `json:"on_timeout,omitempty"`
	IdleExpirySeconds *int64          `json:"idle_expiry_seconds,omitempty"`
	OnIdleTimeout     LifecycleAction `json:"on_idle_timeout,omitempty"`
	WakeOnRequest     *bool           `json:"wake_on_request,omitempty"`
}

func lifecyclePolicyBody(opts *LifecyclePolicyOptions, creating bool) (*lifecyclePolicyWire, error) {
	if opts == nil || *opts == (LifecyclePolicyOptions{}) {
		return nil, nil //nolint:nilnil // An empty policy is omitted on creation.
	}
	body := &lifecyclePolicyWire{
		OnTimeout: opts.OnTimeout, OnIdleTimeout: opts.OnIdleTimeout,
		WakeOnRequest: clonePointer(opts.WakeOnRequest),
	}
	var err error
	body.TimeoutSeconds, err = lifecyclePolicySeconds("Timeout", opts.Timeout)
	if err != nil {
		return nil, err
	}
	body.IdleExpirySeconds, err = lifecyclePolicySeconds("IdleExpiry", opts.IdleExpiry)
	if err != nil {
		return nil, err
	}
	for _, action := range []LifecycleAction{opts.OnTimeout, opts.OnIdleTimeout} {
		switch action {
		case "", LifecycleActionStop, LifecycleActionPause, LifecycleActionDelete:
		default:
			return nil, badRequest("lifecycle policy action must be stop, pause or delete")
		}
	}
	if opts.IdleExpiry == NoTimeout && opts.OnIdleTimeout != "" {
		return nil, badRequest("OnIdleTimeout cannot be set while clearing IdleExpiry")
	}
	if creating && (opts.IdleExpiry > 0) != (opts.OnIdleTimeout != "") {
		return nil, badRequest("IdleExpiry and OnIdleTimeout must be supplied together on creation")
	}
	return body, nil
}

func lifecyclePolicySeconds(name string, value time.Duration) (*int64, error) {
	if value == 0 {
		return nil, nil //nolint:nilnil // Zero omits an optional policy duration.
	}
	seconds := int64(value / time.Second)
	switch {
	case name == "IdleExpiry" && value == NoTimeout:
		seconds = -1
	case value <= 0 || value%time.Second != 0 || seconds > 2147483647:
		return nil, badRequest("lifecycle policy " + name + " must be whole positive seconds up to 2147483647")
	}
	return &seconds, nil
}

func lifecyclePolicyClassSupport(opts *LifecyclePolicyOptions, info SandboxInfo) error {
	if opts == nil {
		return nil
	}
	if lifecycleWakeOnRequest(opts) && !supportsPersistentLinux(info) {
		return badRequest("WakeOnRequest requires a persistent Linux sandbox")
	}
	for _, action := range []LifecycleAction{opts.OnTimeout, opts.OnIdleTimeout} {
		switch action {
		case "", LifecycleActionDelete:
		case LifecycleActionStop:
			if info.RawClass == "gpu" || (info.Persistent != nil && !*info.Persistent) {
				return badRequest("lifecycle policy stop requires a persistent, non-GPU sandbox")
			}
		case LifecycleActionPause:
			// On Windows the API also requires pause to be enabled for the organization.
			if !supportsPersistentLinux(info) && !supportsPersistentWindows(info) {
				return badRequest("lifecycle policy pause requires a persistent Linux or Windows sandbox")
			}
		default:
			return badRequest("lifecycle policy action must be stop, pause or delete")
		}
	}
	return nil
}

func lifecycleWakeOnRequest(opts *LifecyclePolicyOptions) bool {
	return opts.WakeOnRequest != nil && *opts.WakeOnRequest
}

func supportsPersistentLinux(info SandboxInfo) bool {
	// Snapshot creates inherit persistence; only known ephemeral values refuse it.
	return info.Class == SandboxClassLinux && (info.Persistent == nil || *info.Persistent)
}

func supportsPersistentWindows(info SandboxInfo) bool {
	return info.Class == SandboxClassWindows && (info.Persistent == nil || *info.Persistent)
}
