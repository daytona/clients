// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/base64"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daytona/clients/sdk-go/pkg/options"
	"github.com/daytona/clients/sdk-go/pkg/types"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func TestRawCredentialWarningProcessVariants(t *testing.T) {
	for _, operation := range []string{"command", "code", "pty session", "pty connect", "interpreter", "command source", "interpreter source"} {
		t.Run(operation, func(t *testing.T) {
			logged := captureRawCredentialLogs(t)
			bodies := make(chan map[string]json.RawMessage, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !websocket.IsWebSocketUpgrade(r) {
					var body map[string]json.RawMessage
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					bodies <- body
					writeJSONResponse(t, w, http.StatusOK, map[string]any{"result": "ok", "exitCode": 0, "sessionId": "terminal"})
					return
				}
				upgrade := websocket.Upgrader{Subprotocols: []string{ptyExitControlSubprotocol}}
				if operation == "pty connect" {
					var encoded []byte
					for _, protocol := range websocket.Subprotocols(r) {
						if value, found := strings.CutPrefix(protocol, "X-Daytona-Pty-Envs~"); found {
							var err error
							encoded, err = base64.RawURLEncoding.DecodeString(value)
							if err != nil {
								t.Error(err)
							}
						}
					}
					bodies <- map[string]json.RawMessage{"envs": encoded}
				}
				conn, err := upgrade.Upgrade(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.Close()
				if operation == "pty connect" {
					_, _, _ = conn.ReadMessage()
					return
				}
				var body map[string]json.RawMessage
				if err := conn.ReadJSON(&body); err != nil {
					t.Error(err)
					return
				}
				bodies <- body
				if err := conn.WriteJSON(types.OutputMessage{Type: "stdout", Text: "ok"}); err != nil {
					t.Error(err)
				}
				_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
			}))
			t.Cleanup(server.Close)
			toolbox := createTestToolboxClient(server)
			process := NewProcessService(toolbox, nil, types.CodeLanguagePython)
			env := map[string]string{
				"DATABASE_PASSWORD": "opaque-synthetic",
				"CUSTOM_" + strings.Join([]string{"sk", "ant", "private-name"}, "-"): "ghp_" + strings.Repeat("a", 24),
			}
			if strings.HasSuffix(operation, " source") {
				env = nil
			}
			before := maps.Clone(env)
			var err error
			switch operation {
			case "command", "command source":
				result, execErr := process.ExecuteCommand(t.Context(), "echo "+strings.Join([]string{"sk", "ant", "synthetic"}, "-"), options.WithCommandEnv(env))
				err = execErr
				if result != nil {
					require.Equal(t, "ok", result.Result)
				}
			case "code":
				result, codeErr := process.CodeRun(t.Context(), "1", options.WithCodeRunParams(types.CodeRunParams{Env: env}))
				err = codeErr
				if result != nil {
					require.Equal(t, "ok", result.Result)
				}
			case "pty session":
				result, ptyErr := process.CreatePtySession(t.Context(), "terminal", options.WithPtyEnv(env))
				err = ptyErr
				if result != nil {
					require.Equal(t, "terminal", result.ID)
				}
			case "pty connect":
				handle, ptyErr := process.CreatePty(t.Context(), "terminal", options.WithCreatePtyEnv(env))
				err = ptyErr
				if handle != nil {
					require.NoError(t, handle.Disconnect())
				}
			case "interpreter", "interpreter source":
				interpreter := NewCodeInterpreterService(toolbox, nil)
				channels, runErr := interpreter.RunCode(t.Context(), "print('"+strings.Join([]string{"sk", "ant", "synthetic"}, "-")+"')", options.WithEnv(env))
				err = runErr
				if channels != nil {
					result := <-channels.Done
					require.NotNil(t, result)
					require.Nil(t, result.Error)
					require.Equal(t, "ok", result.Stdout)
				}
			}
			require.NoError(t, err)
			warnings := 1
			if env == nil {
				warnings = 0
			}
			requireRawCredentialWarnings(t, logged.String(), warnings)
			require.Equal(t, before, env)
			body := <-bodies
			if env == nil {
				require.NotContains(t, body, "envs")
			} else {
				var actual map[string]string
				require.NoError(t, json.Unmarshal(body["envs"], &actual))
				require.Equal(t, before, actual)
			}
			require.Empty(t, bodies)
		})
	}
}
