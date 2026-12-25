// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pflag takes back-quoted text in a usage string as the value's placeholder,
// so `daytona sandbox stop` in a usage would print as `--flag daytona sandbox
// stop`: no flag's usage may name a placeholder other than its own.
func TestFlagHelp_usageTextNeverReplacesThePlaceholder(t *testing.T) {
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		cmd.Flags().VisitAll(func(flag *pflag.Flag) {
			if name, _ := pflag.UnquoteUsage(flag); strings.Contains(flag.Usage, "`") {
				assert.Failf(t, "garbled placeholder", "%s --%s prints its placeholder as %q", cmd.CommandPath(), flag.Name, name)
			}
		})
		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(NewRoot(io.Discard, io.Discard))
}

func TestSandboxWakeHelp_queueTimeoutTakesADuration(t *testing.T) {
	for _, verb := range []string{"start", "resume", "restart"} {
		t.Run(verb, func(t *testing.T) {
			stdout := &bytes.Buffer{}
			root := NewRoot(stdout, io.Discard)
			root.SetArgs([]string{"sandbox", verb, "--help"})
			require.NoError(t, root.Execute())
			require.Contains(t, stdout.String(), "--queue-timeout DURATION ")
			require.Contains(t, stdout.String(), "'daytona sandbox stop' cancels a pending "+verb)
		})
	}
}
