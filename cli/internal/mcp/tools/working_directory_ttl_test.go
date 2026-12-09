// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/stretchr/testify/require"
)

type directoryAccessCredentials struct {
	creds.Credentials
	access creds.SandboxAccess
}

func (c directoryAccessCredentials) Sandbox(context.Context, string) (creds.SandboxAccess, error) {
	return c.access, nil
}

func TestWorkingDirectoryCacheUsesSuccessAndGuestFailureTTLs(t *testing.T) {
	for _, test := range []struct {
		name     string
		lifetime time.Duration
		valid    bool
	}{
		{"success", 10 * time.Minute, true},
		{"guest failure", 30 * time.Second, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: a real guest HTTP endpoint outside the fake-clock bubble.
			var reads atomic.Int32
			fixture := newDirectoryFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				count := reads.Add(1)
				body := `{"workDir":"/workspace"}`
				if !test.valid && count == 1 {
					body = `{"workDir":"relative"}`
				}
				_, _ = io.WriteString(w, body)
			})
			base := fixture.runtime.Credentials.(*wireCredentials).base
			fixture.runtime.Credentials = directoryAccessCredentials{
				Credentials: fixture.runtime.Credentials,
				access:      creds.SandboxAccess{URL: base + "/proxy/s1", Token: "directory-fixture"},
			}
			route := base + "/proxy"
			detail := gen.Sandbox{Id: "s1", Class: "linux", ToolboxProxyUrl: &route}
			synctest.Test(t, func(t *testing.T) {
				_, err := fixture.runtime.workingDirectory(t.Context(), detail)
				require.Equal(t, test.valid, err == nil)
				// Close idle socket goroutines before advancing virtual time.
				fixture.runtime.Pool.CloseIdleConnections()
				// When: cross the exact expiry boundary without wall-clock waiting.
				<-time.After(test.lifetime - time.Nanosecond)
				_, cachedErr := fixture.runtime.workingDirectory(t.Context(), detail)
				require.Equal(t, test.valid, cachedErr == nil)
				require.Equal(t, int32(1), reads.Load())
				<-time.After(time.Nanosecond)
				path, refreshErr := fixture.runtime.workingDirectory(t.Context(), detail)
				fixture.runtime.Pool.CloseIdleConnections()
				// Then.
				require.NoError(t, refreshErr)
				require.Equal(t, "/workspace", path)
				require.Equal(t, int32(2), reads.Load())
			})
		})
	}
}
