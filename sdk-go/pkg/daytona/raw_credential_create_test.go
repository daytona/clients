// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apiclient "github.com/daytona/clients/api-client-go"
	"github.com/daytona/clients/sdk-go/pkg/options"
	"github.com/daytona/clients/sdk-go/pkg/types"
	"github.com/stretchr/testify/require"
)

func TestRawCredentialWarningCreateVariants(t *testing.T) {
	for _, variant := range []string{"snapshot", "snapshot pointer", "image", "image pointer", "multi node", "multi node pointer"} {
		t.Run(variant, func(t *testing.T) {
			logged := captureRawCredentialLogs(t)
			bodies := make(chan apiclient.CreateSandbox, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body apiclient.CreateSandbox
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				bodies <- body
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("created", "sandbox", apiclient.SANDBOXSTATE_STARTED))
			}))
			t.Cleanup(server.Close)
			client := createTestClientWithServer(t, server)
			env := map[string]string{
				"ACME_API_KEY": "opaque-synthetic",
				"CUSTOM_" + strings.Join([]string{"sk", "ant", "private-name"}, "-"): "ghp_" + strings.Repeat("a", 24),
			}
			before := maps.Clone(env)
			base := types.SandboxBaseParams{
				EnvVars: env,
				Secrets: map[string]string{"ACME_API_KEY": "service-secret"},
			}
			snapshot := types.SnapshotParams{SandboxBaseParams: base, Snapshot: "snapshot"}
			image := types.ImageParams{SandboxBaseParams: base, Image: "alpine"}
			multiNode := types.MultiNodeImageParams{ImageParams: types.ImageParams{
				SandboxBaseParams: base, Image: "alpine", Resources: &types.Resources{GPU: 16, GpuType: []types.GpuType{types.GpuTypeH100}},
			}}
			var params any
			switch variant {
			case "snapshot":
				params = snapshot
			case "snapshot pointer":
				params = &snapshot
			case "image":
				params = image
			case "image pointer":
				params = &image
			case "multi node":
				params = multiNode
			case "multi node pointer":
				params = &multiNode
			}

			for range 2 {
				sandbox, err := client.Create(t.Context(), params, options.WithWaitForStart(false))
				require.NoError(t, err)
				require.Equal(t, "created", sandbox.ID)
				body := <-bodies
				require.Equal(t, before, body.GetEnv())
				require.Equal(t, []map[string]string{{"ACME_API_KEY": "service-secret"}}, body.GetSecrets())
			}
			requireRawCredentialWarnings(t, logged.String(), 2)
			require.Equal(t, before, env)
			require.Empty(t, bodies)
		})
	}
}

func TestRawCredentialWarningFollowsCreateValidation(t *testing.T) {
	for _, variant := range []string{"language", "interval", "multi node"} {
		t.Run(variant, func(t *testing.T) {
			logged := captureRawCredentialLogs(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("invalid create must not make a request")
				w.WriteHeader(http.StatusInternalServerError)
			}))
			t.Cleanup(server.Close)
			client := createTestClientWithServer(t, server)
			base := types.SandboxBaseParams{EnvVars: map[string]string{"ANTHROPIC_API_KEY": "opaque-synthetic"}}
			var params any
			switch variant {
			case "language":
				base.Language = "invalid"
				params = types.SnapshotParams{SandboxBaseParams: base}
			case "interval":
				interval := -1
				base.AutoStopInterval = &interval
				params = types.ImageParams{SandboxBaseParams: base, Image: "alpine"}
			case "multi node":
				params = types.MultiNodeImageParams{ImageParams: types.ImageParams{SandboxBaseParams: base, Image: "alpine"}}
			}
			_, err := client.Create(t.Context(), params)
			require.Error(t, err)
			requireRawCredentialWarnings(t, logged.String(), 0)
		})
	}
}
