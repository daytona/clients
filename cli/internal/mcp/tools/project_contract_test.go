// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type projectContractContent struct {
	Content map[string]struct {
		Schema *jsonschema.Schema `json:"schema"`
	} `json:"content"`
}

type projectContractOperation struct {
	RequestBody projectContractContent            `json:"requestBody"`
	Responses   map[string]projectContractContent `json:"responses"`
}

func contractProjectHandler(t *testing.T, handler http.HandlerFunc) http.HandlerFunc {
	t.Helper()
	raw, err := os.ReadFile("../../../../contract/api-openapi.json")
	require.NoError(t, err)
	raw = bytes.ReplaceAll(raw, []byte("#/components/schemas/"), []byte("#/$defs/"))
	var document struct {
		Components struct {
			Schemas map[string]*jsonschema.Schema `json:"schemas"`
		} `json:"components"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(raw, &document))
	validate := func(schema *jsonschema.Schema, body []byte) {
		if schema == nil {
			return
		}
		root := *schema
		root.Defs = document.Components.Schemas
		resolved, err := root.Resolve(nil)
		if !assert.NoError(t, err) {
			return
		}
		var value any
		if assert.NoError(t, json.Unmarshal(body, &value)) {
			assert.NoError(t, resolved.Validate(value))
		}
	}
	return func(w http.ResponseWriter, req *http.Request) {
		actual := strings.Split(req.URL.Path, "/")
		var operation projectContractOperation
		found := false
		if raw := document.Paths[req.URL.Path][strings.ToLower(req.Method)]; raw != nil {
			assert.NoError(t, json.Unmarshal(raw, &operation))
			found = true
		}
		for template, methods := range document.Paths {
			if found {
				break
			}
			parts := strings.Split(template, "/")
			if len(parts) != len(actual) {
				continue
			}
			matches := true
			for i, part := range parts {
				if part != actual[i] && !strings.HasPrefix(part, "{") {
					matches = false
					break
				}
			}
			if !matches {
				continue
			}
			if raw := methods[strings.ToLower(req.Method)]; raw != nil {
				assert.NoError(t, json.Unmarshal(raw, &operation))
				found = true
				break
			}
		}
		if !assert.True(t, found, "contract route for %s %s", req.Method, req.URL.Path) {
			w.WriteHeader(500)
			return
		}
		body, err := io.ReadAll(req.Body)
		assert.NoError(t, err)
		req.Body = io.NopCloser(bytes.NewReader(body))
		validate(operation.RequestBody.Content["application/json"].Schema, body)
		recorder := httptest.NewRecorder()
		handler(recorder, req)
		reply, found := operation.Responses[strconv.Itoa(recorder.Code)]
		assert.True(t, found, "contract response for %s %s: %d", req.Method, req.URL.Path, recorder.Code)
		validate(reply.Content["application/json"].Schema, recorder.Body.Bytes())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	}
}

func TestProjectToolsAgainstAPIContract(t *testing.T) {
	// Given: all six project tools against contract-validated API exchanges.
	const detail = `{"id":"s1","name":"fixture","class":"linux","status":"paused","cpu":1,"memory_mib":1024,"disk_mib":1024,"cores_max":1,"region_id":"earth","port_map":[]}`
	for _, test := range []struct {
		tool string
		args map[string]any
	}{
		{"sandbox_create", map[string]any{}},
		{"sandbox_list", map[string]any{}},
		{"sandbox_delete", map[string]any{"sandbox": "s1"}},
		{"sandbox_preview_url", map[string]any{"sandbox": "s1", "port": 8080}},
		{"sandbox_upload_url", map[string]any{"sandbox": "s1", "path": "/tmp/data"}},
		{"sandbox_download_url", map[string]any{"sandbox": "s1", "path": "/tmp/data"}},
	} {
		t.Run(test.tool, func(t *testing.T) {
			runtime := testRuntime(t, contractProjectHandler(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					w.WriteHeader(403)
					_, _ = io.WriteString(w, `{"code":"FORBIDDEN","message":"read:limits"}`)
				case "/sandboxes":
					w.WriteHeader(202)
					_, _ = io.WriteString(w, `{"id":"s1","name":"fixture","status":"running","toolbox_proxy_url":"https://tools.example.test","region_id":"us","wait_cap_seconds":30}`)
				case "/sandboxes/s1":
					if req.Method == http.MethodDelete {
						w.WriteHeader(202)
						_, _ = io.WriteString(w, `{"id":"s1","status":"deleting"}`)
						return
					}
					_, _ = io.WriteString(w, strings.ReplaceAll(detail, `"paused"`, `"running"`))
				case "/sandboxes/search":
					_, _ = io.WriteString(w, `{"sandboxes":[`+strings.TrimSuffix(detail, "}")+`,"cursor":"cursor"}],"total":1,"total_relation":"eq"}`)
				case "/sandboxes/s1/ports/8080":
					_, _ = io.WriteString(w, `{"port":8080,"public":false,"url":"https://app.example.test","created_at":"2026-12-01T00:00:00Z"}`)
				case "/sandboxes/s1/ports/8080/signed-preview-urls":
					w.WriteHeader(201)
					_, _ = io.WriteString(w, `{"url":"https://app.example.test/signed","token":"fixture","expires_at":"2026-12-02T00:00:00Z"}`)
				case "/sandboxes/s1/files/sign":
					var body map[string]any
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
					body["url"], body["signature"] = "https://files.example.test/signed", "fixture"
					assert.NoError(t, json.NewEncoder(w).Encode(body))
				default:
					// Preview listening uses a scoped token; refuse it to report unknown.
					assert.Equal(t, "/sandboxes/s1/access-token", req.URL.Path)
					w.WriteHeader(403)
					_, _ = io.WriteString(w, `{"code":"FORBIDDEN","message":"write:sandboxes"}`)
				}
			}))
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions[test.tool], test.args)
			// Then: the MCP output is also validated by callProject.
			require.False(t, result.IsError)
		})
	}
}
