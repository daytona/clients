// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"strconv"

	gen "github.com/daytona/clients/cli/gen/api"
)

func projectLifecycleKV(p gen.ProjectLifecyclePolicy) [][2]string {
	kv := [][2]string{
		{"policy.ephemeral.timeout_seconds", formatInt64Ptr(p.Policy.Ephemeral.TimeoutSeconds)},
		{"policy.ephemeral.idle_timeout_seconds", formatInt64Ptr(p.Policy.Ephemeral.IdleTimeoutSeconds)},
		{"policy.persistent.timeout_seconds", formatInt64Ptr(p.Policy.Persistent.TimeoutSeconds)},
		{"policy.persistent.on_timeout", formatPtr(p.Policy.Persistent.OnTimeout)},
		{"policy.persistent.idle_timeout_seconds", formatInt64Ptr(p.Policy.Persistent.IdleTimeoutSeconds)},
		{"policy.persistent.on_idle_timeout", formatPtr(p.Policy.Persistent.OnIdleTimeout)},
		{"policy.persistent.wake_on_request", strconv.FormatBool(p.Policy.Persistent.WakeOnRequest)},
	}
	for _, block := range []struct {
		name   string
		policy gen.EffectiveLifecyclePolicy
	}{
		{"linux.ephemeral", p.Effective.Linux.Ephemeral},
		{"linux.persistent", p.Effective.Linux.Persistent},
		{"macos.ephemeral", p.Effective.Macos.Ephemeral},
		{"macos.persistent", p.Effective.Macos.Persistent},
	} {
		prefix := "effective." + block.name + "."
		v := block.policy
		kv = append(kv,
			[2]string{prefix + "timeout_seconds", formatInt64Ptr(v.TimeoutSeconds)},
			[2]string{prefix + "on_timeout", formatPtr(v.OnTimeout)},
			[2]string{prefix + "timeout_source", string(v.TimeoutSource)},
			[2]string{prefix + "timeout_capped", strconv.FormatBool(v.TimeoutCapped)},
			[2]string{prefix + "idle_timeout_seconds", formatInt64Ptr(v.IdleTimeoutSeconds)},
			[2]string{prefix + "on_idle_timeout", formatPtr(v.OnIdleTimeout)},
			[2]string{prefix + "wake_on_request", strconv.FormatBool(v.WakeOnRequest)},
		)
	}
	return kv
}
