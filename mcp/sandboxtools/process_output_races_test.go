// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestProcessOutput_whenFinalFrameArrivesAfterPageSnapshotReadsItOnce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal bool
		initial  string
	}{
		{name: "empty early eof", terminal: true},
		{name: "empty short page"},
		{name: "nonempty early eof", terminal: true, initial: "first\n"},
		{name: "nonempty short page", initial: "first\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			daemon := sandboxtest.New(t)
			id := daemon.PutProcess(sandboxtest.Process{KeepLogs: "until_cleanup"})
			if tc.initial != "" {
				daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte(tc.initial)})
			}
			if tc.terminal {
				daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
			}
			daemon.AfterLogPage(id, func() {
				daemon.AppendLog(id, sandboxtest.LogFrame{Data: []byte("final")})
				daemon.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
			})
			// When
			text := readProcessOutput(t, daemon, outputQuery{ProcessID: id})
			// Then
			require.Equal(t, [2]string{tc.initial + "final", ""}, outputSections(t, text))
			require.Equal(t, "exited", outputHeader(text, "status"))
			pages := 0
			for _, request := range daemon.Requests() {
				if request.Path == "/processes/"+id+"/logs" {
					pages++
				}
			}
			require.Equal(t, 2, pages)
		})
	}
}
