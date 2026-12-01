// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestSandboxLifecycle_rejectsWakeInput_whenFileSuppliesIt(t *testing.T) {
	for _, command := range []string{"create", "create-from-snapshot", "create-macos", "update"} {
		for _, value := range []string{"true", "false", "null"} {
			t.Run(command+"/"+value, func(t *testing.T) {
				// Given
				body := `{"lifecycle_policy":{"wake_on_request":` + value + `}}`
				args := []string{"sandbox", command}
				switch command {
				case "create":
					args = append(args, "--persistent")
				case "create-from-snapshot":
					args = append(args, "snap_example")
				case "create-macos":
					args = append(args, "--image", "mac", "--persistent", "--yes")
				case "update":
					args = append(args, "11111111-1111-1111-1111-111111111111", "--label", "env=dev")
				}
				path := filepath.Join(t.TempDir(), "body.json")
				require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
				args = append(args, "--file", path, "--idle-timeout", "1m")
				// When
				_, _, err := runCLI(t, args, nil)
				// Then (the harness also rejects any HTTP request).
				require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
				require.ErrorContains(t, err, "wake_on_request")
			})
		}
	}
}

func TestLifecycle_rejectsWakeFlag_whenSupplied(t *testing.T) {
	for _, args := range [][]string{
		{"sandbox", "create", "--persistent", "--wake-on-request"},
		{"sandbox", "create-from-snapshot", "snap_example", "--wake-on-request=false"},
		{"sandbox", "update", "11111111-1111-1111-1111-111111111111", "--wake-on-request=false"},
		{"project", "lifecycle", "set", "--persistent-wake-on-request"},
	} {
		t.Run(fixtureJSON(args), func(t *testing.T) {
			// Given: no expected HTTP requests.
			// When
			_, _, err := runCLI(t, args, nil)
			// Then
			require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
			require.ErrorContains(t, err, "unknown flag")
		})
	}
}
