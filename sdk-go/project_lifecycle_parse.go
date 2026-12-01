// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"math"
	"time"
)

func parseProjectLifecyclePolicy(raw json.RawMessage) (*ProjectLifecyclePolicy, error) {
	object := accountResponse(raw, "project lifecycle policy")
	defaults := object.nested("policy", false)
	ephemeral := defaults.nested("ephemeral", false)
	persistent := defaults.nested("persistent", false)
	result := &ProjectLifecyclePolicy{
		Defaults: ProjectLifecycleDefaults{
			Ephemeral: EphemeralLifecycleDefaults{
				Timeout:     projectLifecycleDuration(*ephemeral, "timeout_seconds"),
				IdleTimeout: projectLifecycleDuration(*ephemeral, "idle_timeout_seconds"),
			},
			Persistent: PersistentLifecycleDefaults{
				Timeout:       projectLifecycleDuration(*persistent, "timeout_seconds"),
				OnTimeout:     projectLifecycleAction(*persistent, "on_timeout"),
				IdleTimeout:   projectLifecycleDuration(*persistent, "idle_timeout_seconds"),
				OnIdleTimeout: projectLifecycleAction(*persistent, "on_idle_timeout"),
				WakeOnRequest: projectLifecycleBool(*persistent, "wake_on_request"),
			},
		},
	}
	effective := object.nested("effective", false)
	for _, entry := range []struct {
		name   string
		target *EffectiveClassLifecyclePolicies
	}{
		{"linux", &result.Effective.Linux},
		{"macos", &result.Effective.MacOS},
	} {
		class := effective.nested(entry.name, false)
		entry.target.Ephemeral = parseEffectiveLifecyclePolicy(*class.nested("ephemeral", false))
		entry.target.Persistent = parseEffectiveLifecyclePolicy(*class.nested("persistent", false))
	}
	if *object.err != nil {
		return nil, *object.err
	}
	return result, nil
}

func parseEffectiveLifecyclePolicy(object accountObject) EffectiveLifecyclePolicy {
	result := EffectiveLifecyclePolicy{
		Timeout:          projectLifecycleDuration(object, "timeout_seconds"),
		OnTimeout:        projectLifecycleAction(object, "on_timeout"),
		IdleTimeout:      projectLifecycleDuration(object, "idle_timeout_seconds"),
		OnIdleTimeout:    projectLifecycleAction(object, "on_idle_timeout"),
		TimeoutCapped:    projectLifecycleBool(object, "timeout_capped"),
		RawTimeoutSource: object.text("timeout_source", true),
		WakeOnRequest:    projectLifecycleBool(object, "wake_on_request"),
	}
	switch result.RawTimeoutSource {
	case "project":
		result.TimeoutSource = TimeoutSourceProject
	case "platform":
		result.TimeoutSource = TimeoutSourcePlatform
	case "none":
		result.TimeoutSource = TimeoutSourceNone
	default:
		result.TimeoutSource = TimeoutSourceUnknown
	}
	return result
}

func projectLifecycleDuration(object accountObject, name string) *time.Duration {
	seconds := object.optionalInteger(name, true)
	if seconds == nil {
		return nil
	}
	if *seconds > math.MaxInt64/int64(time.Second) || *seconds < math.MinInt64/int64(time.Second) {
		object.fail(name, badRequest("value overflows time.Duration"))
		return nil
	}
	value := time.Duration(*seconds) * time.Second
	return &value
}

func projectLifecycleAction(object accountObject, name string) LifecycleAction {
	object.nullable(name)
	return LifecycleAction(object.text(name, false))
}

func projectLifecycleBool(object accountObject, name string) bool {
	value, err := field[bool](object.fields, name, true)
	object.fail(name, err)
	return value
}
