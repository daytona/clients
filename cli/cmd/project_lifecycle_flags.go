// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/spf13/cobra"
)

type projectLifecycleFlags struct {
	ephemeralTimeout, ephemeralIdle   secondsFlag
	persistentTimeout, persistentIdle secondsFlag
	onTimeout, onIdleTimeout          string
	wakeOnRequest                     bool
	clearEphemeral, clearPersistent   bool
}

func (f *projectLifecycleFlags) register(cmd *cobra.Command) {
	fs := cmd.Flags()
	addSecondsFlag(fs, &f.ephemeralTimeout, "ephemeral-timeout", "", "replacement ephemeral maximum lifetime (e.g. 1h)")
	f.ephemeralIdle.min = minIdleSeconds
	addSecondsFlag(fs, &f.ephemeralIdle, "ephemeral-idle-timeout", "", "replacement ephemeral idle timeout (at least 1m)")
	addSecondsFlag(fs, &f.persistentTimeout, "persistent-timeout", "", "replacement persistent maximum lifetime (e.g. 2h)")
	f.persistentIdle.min = minIdleSeconds
	addSecondsFlag(fs, &f.persistentIdle, "persistent-idle-timeout", "", "replacement persistent idle timeout (at least 1m)")
	fs.StringVar(&f.onTimeout, "persistent-on-timeout", "", "replacement maximum-lifetime action: delete, stop, pause")
	fs.StringVar(&f.onIdleTimeout, "persistent-on-idle-timeout", "", "replacement idle action: delete, stop, pause")
	fs.BoolVar(&f.wakeOnRequest, "persistent-wake-on-request", false, "wake new persistent Linux sandboxes on authenticated toolbox, SSH and private-preview requests; =false turns off")
	fs.BoolVar(&f.clearEphemeral, "clear-ephemeral", false, "clear the entire ephemeral defaults block")
	fs.BoolVar(&f.clearPersistent, "clear-persistent", false, "clear the entire persistent defaults block")
}

func (f projectLifecycleFlags) request(cmd *cobra.Command) (projectLifecycleUpdate, error) {
	var result projectLifecycleUpdate
	ephemeral := &gen.UpdateEphemeralLifecycleDefaults{}
	persistent := &gen.UpdatePersistentLifecycleDefaults{}
	for _, name := range []string{
		"ephemeral-timeout", "ephemeral-idle-timeout", "persistent-timeout",
		"persistent-idle-timeout", "persistent-on-timeout", "persistent-on-idle-timeout",
		"persistent-wake-on-request",
	} {
		if !cmd.Flags().Changed(name) {
			continue
		}
		switch {
		case strings.HasPrefix(name, "ephemeral-"):
			if f.clearEphemeral {
				return result, cerr.Usage("--clear-ephemeral cannot combine with --%s", name)
			}
			result.Ephemeral = &ephemeral
		default:
			if f.clearPersistent {
				return result, cerr.Usage("--clear-persistent cannot combine with --%s", name)
			}
			result.Persistent = &persistent
		}
		switch name {
		case "ephemeral-timeout":
			ephemeral.TimeoutSeconds = &f.ephemeralTimeout.seconds
		case "ephemeral-idle-timeout":
			ephemeral.IdleTimeoutSeconds = &f.ephemeralIdle.seconds
		case "persistent-timeout":
			persistent.TimeoutSeconds = &f.persistentTimeout.seconds
		case "persistent-idle-timeout":
			persistent.IdleTimeoutSeconds = &f.persistentIdle.seconds
		case "persistent-wake-on-request":
			persistent.WakeOnRequest = &f.wakeOnRequest
		case "persistent-on-timeout", "persistent-on-idle-timeout":
			raw := f.onTimeout
			if name == "persistent-on-idle-timeout" {
				raw = f.onIdleTimeout
			}
			var action gen.LifecycleAction
			switch raw {
			case "delete":
				action = gen.LifecycleActionDelete
			case "stop":
				action = gen.LifecycleActionStop
			case "pause":
				action = gen.LifecycleActionPause
			default:
				return result, cerr.Usage("--%s must be delete, stop or pause", name)
			}
			if name == "persistent-on-timeout" {
				persistent.OnTimeout = &action
			} else {
				persistent.OnIdleTimeout = &action
			}
		}
	}
	if f.clearEphemeral {
		var cleared *gen.UpdateEphemeralLifecycleDefaults
		result.Ephemeral = &cleared
	}
	if f.clearPersistent {
		var cleared *gen.UpdatePersistentLifecycleDefaults
		result.Persistent = &cleared
	}
	if result.Ephemeral == nil && result.Persistent == nil {
		return result, cerr.Usage("nothing to update").WithHint("pass lifecycle block flags, --clear-ephemeral or --clear-persistent")
	}
	return result, nil
}
