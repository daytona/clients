// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestMutationError_whenDeliveryVariesOffersSafeRecovery(t *testing.T) {
	for _, tool := range []struct{ name, args string }{
		{"sandbox_exec", `{"command":"perform-action"}`},
		{"sandbox_write_file", `{"path":"/app/file","content":"data"}`},
	} {
		for _, delivery := range []sandboxtools.Delivery{sandboxtools.NotDelivered, sandboxtools.DeliveryUnknown} {
			for _, code := range []string{"SERVICE_UNAVAILABLE", "OVERLOADED", "BAD_GATEWAY", "CONNECTION_FAILED"} {
				t.Run(tool.name+"/"+code+"/"+string(rune('0'+delivery)), func(t *testing.T) {
					// Given
					daemon := sandboxtest.New(t)
					daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
						if req.Method == http.MethodPost {
							return &sandboxtools.OutcomeError{Code: code, Delivery: delivery}
						}
						return nil
					})
					state := sandboxtools.NewState(sandboxtools.StateConfig{})
					defer state.Close()
					// When
					result := sandboxtools.Run(t.Context(), state, sandboxtools.Env{
						SandboxID: "sandbox", Daemon: daemon, OS: sandboxtools.OSLinux,
						Grant: sandboxtools.Grant{Exec: true, FS: true},
					}, tool.name, json.RawMessage(tool.args), nil)
					defer result.Release()
					// Then
					require.Equal(t, code, result.Code)
					require.Equal(t, delivery == sandboxtools.DeliveryUnknown, result.Delivered)
					text := fileResultText(t, result)
					if result.Delivered {
						require.NotContains(t, strings.ToLower(text), "retry")
						require.Contains(t, text, "sandbox_process_list")
						require.Contains(t, text, "re-read the file")
					} else if code == "SERVICE_UNAVAILABLE" || code == "OVERLOADED" {
						require.Contains(t, text, "retry shortly")
					}
					mutations := 0
					for _, request := range daemon.Requests() {
						if request.Method == http.MethodPost {
							mutations++
						}
					}
					require.Equal(t, 1, mutations)
				})
			}
		}
	}
}

func TestExecError_whenReadFailsAfterCreateKeepsMutationWarning(t *testing.T) {
	// Given
	fixture := newExecFixture(t)
	fixture.daemon.SetOutcome(func(req *http.Request) *sandboxtools.OutcomeError {
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/processes/") {
			return &sandboxtools.OutcomeError{Code: "SERVICE_UNAVAILABLE", Delivery: sandboxtools.NotDelivered}
		}
		return nil
	})
	// When
	result := fixture.run(t.Context(), execToolInput{Command: "perform-action"})
	// Then
	require.Equal(t, "SERVICE_UNAVAILABLE", result.Code)
	require.True(t, result.Delivered)
	require.NotContains(t, fileResultText(t, result), "retry")
	require.Contains(t, fileResultText(t, result), "sandbox_process_list")
}
