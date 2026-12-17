// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func modeProfile(t *testing.T, base string) *creds.Profile {
	t.Helper()
	dir := t.TempDir()
	a, err := app.Load(app.Globals{APIURL: base, APIKey: "test", APIKeySet: true}, io.Discard, io.Discard, func(key string) string {
		if key == "DAYTONA_CONFIG_DIR" {
			return dir
		}
		return ""
	})
	require.NoError(t, err)
	return creds.NewProfile(a)
}

func modeClient(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	st, ct := mcp.NewInMemoryTransports()
	ss, err := server.Connect(t.Context(), st, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ss.Close()) })
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := client.Connect(t.Context(), ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cs.Close()) })
	return cs
}

func TestOneSandboxInstructionsUseOnlyAPIFactsAndNeverTouchToolbox(t *testing.T) {
	for _, class := range []string{"linux", "gpu", "windows", "macos", "future"} {
		t.Run(class, func(t *testing.T) {
			// Given: a malicious proxy has no opportunity to supply instruction text.
			var toolboxRequests atomic.Int64
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path != "/sandboxes/s1" {
					toolboxRequests.Add(1)
					w.WriteHeader(500)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]string{"id": "s1", "class": class, "status": "paused", "toolbox_proxy_url": "https://proxy.example.test/toolbox"})
			}))
			defer upstream.Close()
			profile := modeProfile(t, upstream.URL)
			releases := &ResultReleases{}
			t.Cleanup(releases.Close)
			opts := Options{Credentials: profile, Sandbox: "s1", Version: "test", Transport: HTTP, Results: releases}
			expectedOS := sandboxtools.OSUnknown
			switch class {
			case "linux", "gpu":
				expectedOS = sandboxtools.OSLinux
			case "windows":
				expectedOS = sandboxtools.OSWindows
			case "macos":
				expectedOS = sandboxtools.OSMacOS
			}
			activity := sandboxtools.ActivityUnknown
			if class == "macos" {
				activity = sandboxtools.ActivityCalls
			}
			want := sandboxtools.Instructions(sandboxtools.InstructionInputs{OS: expectedOS, Tools: sandboxtools.ToolsBoth, Workdir: true, Activity: activity, Links: true})
			// When: reconnect repeatedly, without making a tool call.
			for range 10 {
				client := modeClient(t, New(opts))
				require.Equal(t, want, client.InitializeResult().Instructions)
				list, err := client.ListTools(t.Context(), nil)
				require.NoError(t, err)
				require.Len(t, list.Tools, 11)
				require.Equal(t, "private", list.CacheScope)
				require.Equal(t, 60000, list.TTLMs)
				for _, tool := range list.Tools {
					raw, err := json.Marshal(tool.InputSchema)
					require.NoError(t, err)
					var schema struct {
						Properties map[string]json.RawMessage `json:"properties"`
					}
					require.NoError(t, json.Unmarshal(raw, &schema))
					require.NotContains(t, schema.Properties, "sandbox")
				}
			}
			// Then: initialize/list never mint access or hold activity.
			require.Zero(t, toolboxRequests.Load())
		})
	}
}

func TestToolsListBudgetsAndGoldenContracts(t *testing.T) {
	// Given: no tool call requires a live account.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/sandboxes/s1" {
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"paused"}`)
			return
		}
		t.Errorf("unexpected %s", req.URL.Path)
		w.WriteHeader(500)
	}))
	defer upstream.Close()
	for _, mode := range []struct {
		name                 string
		fixed, writes, noAPI bool
		count                int
	}{{"project", false, false, false, 16}, {"project-writes", false, true, false, 17}, {"one-sandbox", true, false, false, 11},
		{"project-no-api", false, false, true, 14}} {
		t.Run(mode.name, func(t *testing.T) {
			fixed := mode.fixed
			releases := &ResultReleases{}
			t.Cleanup(releases.Close)
			options := Options{Credentials: modeProfile(t, upstream.URL), Transport: HTTP, Version: "test", APIWrites: mode.writes, NoAPI: mode.noAPI, Results: releases}
			if fixed {
				options.Sandbox = "s1"
			}
			client := modeClient(t, New(options))
			// When.
			result, err := client.ListTools(t.Context(), nil)
			require.NoError(t, err)
			// Then.
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.Len(t, result.Tools, mode.count)
			require.Equal(t, "private", result.CacheScope)
			require.Equal(t, 60000, result.TTLMs)
			require.LessOrEqual(t, utf8.RuneCount(raw), 24000)
			t.Logf("%s tools/list: %d characters", mode.name, utf8.RuneCount(raw))
			module := map[string]*mcp.Tool{}
			for _, tool := range sandboxtools.Definitions(!fixed) {
				module[tool.Name] = tool
			}
			own := []*mcp.Tool{}
			for _, tool := range result.Tools {
				if expected, ok := module[tool.Name]; ok {
					a, err := json.Marshal(expected)
					require.NoError(t, err)
					b, err := json.Marshal(tool)
					require.NoError(t, err)
					require.JSONEq(t, string(a), string(b))
				} else {
					own = append(own, tool)
				}
				require.NotNil(t, tool.Annotations)
				require.NotNil(t, tool.Annotations.OpenWorldHint)
			}
			if fixed {
				require.Len(t, own, 3)
				golden(t, "one-sandbox.json", result.Tools)
			} else if mode.writes {
				require.Len(t, own, 9)
				body, err := json.Marshal(own)
				require.NoError(t, err)
				require.LessOrEqual(t, utf8.RuneCount(body), 9000)
				golden(t, "project-tools.json", own)
			} else if mode.noAPI {
				require.Len(t, own, 6)
				for _, tool := range own {
					require.False(t, strings.HasPrefix(tool.Name, "daytona_api_"), tool.Name)
				}
			} else {
				require.Len(t, own, 8)
				for _, tool := range own {
					require.NotEqual(t, "daytona_api_write", tool.Name)
				}
			}
			if !fixed {
				golden(t, mode.name+".json", result.Tools)
			}
		})
	}
}

func TestProjectInstructionsMentionTheAPIToolsOnlyWhenListed(t *testing.T) {
	for _, noAPI := range []bool{false, true} {
		t.Run(fmt.Sprint("no-api=", noAPI), func(t *testing.T) {
			// Given.
			releases := &ResultReleases{}
			t.Cleanup(releases.Close)
			options := Options{Credentials: modeProfile(t, "https://api.example.test"), Transport: HTTP, Version: "test", NoAPI: noAPI, Results: releases}
			// When.
			client := modeClient(t, New(options))
			// Then: the default text is unchanged; without the tools, nothing names them.
			instructions := client.InitializeResult().Instructions
			if noAPI {
				require.Equal(t, instructionsWithoutAPI, instructions)
				require.NotContains(t, instructions, "daytona_api")
			} else {
				require.Equal(t, Instructions, instructions)
			}
		})
	}
}

func golden(t *testing.T, name string, tools []*mcp.Tool) {
	t.Helper()
	contract := struct {
		Tools         []*mcp.Tool                            `json:"tools"`
		ErrorCodes    []sandboxtools.CodeDescription         `json:"error_codes"`
		JSONRPCErrors []sandboxtools.JSONRPCErrorDescription `json:"jsonrpc_errors"`
	}{tools, sandboxtools.ErrorCodes(), sandboxtools.JSONRPCErrors()}
	raw, err := json.MarshalIndent(contract, "", "  ")
	require.NoError(t, err)
	raw = append(raw, '\n')
	file := filepath.Join("testdata", name)
	if os.Getenv("UPDATE_MCP_GOLDENS") == "1" {
		require.NoError(t, os.MkdirAll(filepath.Dir(file), 0755))
		require.NoError(t, os.WriteFile(file, raw, 0644))
		return
	}
	want, err := os.ReadFile(file)
	require.NoError(t, err, "regenerate intentionally with UPDATE_MCP_GOLDENS=1")
	require.Equal(t, strings.TrimSpace(string(want)), strings.TrimSpace(string(raw)))
}
