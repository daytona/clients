// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateUsesImportedImageRegion(t *testing.T) {
	// Given: the default region may change while an import completes.
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/orgs/org/limits":
			_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
		case "/images":
			_, _ = io.WriteString(w, `{"id":"img_import","status":"building"}`)
		case "/images/img_import":
			_, _ = io.WriteString(w, `{"id":"img_import","status":"ready","region_id":"import-region"}`)
		case "/sandboxes":
			var body gen.CreateSandboxRequest
			assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
			assert.Equal(t, "img_import", value(body.Image))
			assert.Equal(t, "import-region", value(body.RegionId))
			_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
		case "/sandboxes/s1":
			_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
		default:
			t.Errorf("unexpected %s", req.URL.Path)
			w.WriteHeader(500)
		}
	})
	client, definitions := projectClient(t, runtime)
	// When.
	result := callProject(t, client, definitions["sandbox_create"], map[string]any{"image": "python:3.12"})
	// Then.
	require.False(t, result.IsError)
}

func TestCreateKeepsTheCallersRegionWhenTheImportHasNone(t *testing.T) {
	for _, image := range []string{
		`{"id":"img_import","status":"ready"}`,
		`{"id":"img_import","status":"ready","region_id":null}`,
		`{"id":"img_import","status":"ready","region_id":" "}`,
	} {
		for _, args := range []map[string]any{{"image": "python:3.12"}, {"image": "python:3.12", "region": "eu"}} {
			t.Run(fmt.Sprintf("%s %v", image, args["region"]), func(t *testing.T) {
				// Given: an API that returns no region for the imported image.
				var created map[string]any
				runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
					switch req.URL.Path {
					case "/orgs/org/limits":
						_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
					case "/regions":
						_, _ = io.WriteString(w, `{"regions":[{"id":"eu","name":"EU","available":true,"parent_region_ids":[]}],"default_region_id":null,"default_region_pinned":false}`)
					case "/images":
						var imported map[string]any
						assert.NoError(t, json.NewDecoder(req.Body).Decode(&imported))
						want := map[string]any{"source": map[string]any{"type": "registry", "ref": "python:3.12"}}
						if region := args["region"]; region != nil {
							want["builder_sandbox"] = map[string]any{"region_id": region}
						}
						assert.Equal(t, want, imported)
						// The caller named a sandbox region, not a deprecated image option.
						assert.Equal(t, "none", req.Header.Get("X-Daytona-Deprecated"))
						_, _ = io.WriteString(w, `{"id":"img_import","status":"building"}`)
					case "/images/img_import":
						_, _ = io.WriteString(w, image)
					case "/sandboxes":
						assert.NoError(t, json.NewDecoder(req.Body).Decode(&created))
						_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
					case "/sandboxes/s1":
						_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
					default:
						t.Errorf("unexpected %s", req.URL.Path)
						w.WriteHeader(http.StatusInternalServerError)
					}
				})
				client, definitions := projectClient(t, runtime)
				// When.
				result := callProject(t, client, definitions["sandbox_create"], args)
				// Then: the sandbox gets the caller's region, or none.
				require.False(t, result.IsError)
				require.Equal(t, "img_import", created["image"])
				require.Equal(t, args["region"], created["region_id"])
			})
		}
	}
}

func TestCreateImportsImageInTheDefaultRegionWithoutCatalogLookup(t *testing.T) {
	for _, region := range []string{" \t ", "local", " LOCAL "} {
		t.Run(region, func(t *testing.T) {
			// Given: default-region import succeeds even when the region catalog is unavailable.
			var imported map[string]any
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
				case "/images":
					assert.NoError(t, json.NewDecoder(req.Body).Decode(&imported))
					_, _ = io.WriteString(w, `{"id":"img_import","status":"building"}`)
				case "/images/img_import":
					_, _ = io.WriteString(w, `{"id":"img_import","status":"ready","region_id":"default-region"}`)
				case "/sandboxes":
					_, _ = io.WriteString(w, `{"id":"s1","status":"running"}`)
				case "/sandboxes/s1":
					_, _ = io.WriteString(w, `{"id":"s1","class":"linux","status":"running"}`)
				case "/regions":
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					t.Errorf("unexpected %s", req.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], map[string]any{"image": "python:3.12", "region": region})
			// Then: an accepted import is not misreported as a failed create, and names no region.
			require.False(t, result.IsError)
			require.Equal(t, map[string]any{"source": map[string]any{"type": "registry", "ref": "python:3.12"}}, imported)
		})
	}
}

func TestCreateImageFailuresDoNotCreateSandbox(t *testing.T) {
	for _, test := range []struct {
		name, image, reply, code string
		status                   int
	}{
		{"failed import", "python:3.12", `{"id":"img_import","status":"failed","error":"pull failed"}`, "IMAGE_IMPORT_FAILED", 200},
		{"malformed ready", "python:3.12", `{"status":"ready"}`, "BAD_REQUEST", 200},
		{"bare name", "python", `{"code":"IMAGE_NOT_FOUND","message":"project image missing"}`, "IMAGE_NOT_FOUND", 404},
		{"unrelated not found", "python", `{"code":"REGION_NOT_FOUND","message":"region missing"}`, "REGION_NOT_FOUND", 404},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given.
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/orgs/org/limits":
					_, _ = io.WriteString(w, `{"sandbox_timeout":{"max_seconds":86400}}`)
				case "/images":
					_, _ = io.WriteString(w, `{"id":"img_import","status":"building"}`)
				case "/images/img_import", "/sandboxes":
					if req.URL.Path == "/sandboxes" {
						assert.Equal(t, "python", test.image)
					}
					w.Header().Set("X-Daytona-Trace-Id", "image-trace")
					w.WriteHeader(test.status)
					_, _ = io.WriteString(w, test.reply)
				default:
					t.Errorf("unexpected %s", req.URL.Path)
					w.WriteHeader(500)
				}
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_create"], map[string]any{"image": test.image})
			// Then.
			require.True(t, result.IsError)
			require.Equal(t, test.code, result.Meta["com.daytona/error_code"])
			text := result.Content[0].(*mcp.TextContent).Text
			if test.name == "bare name" {
				require.Contains(t, text, "python:3.12")
				require.Contains(t, text, "image-trace")
			}
			if test.name == "unrelated not found" {
				require.NotContains(t, text, "python:3.12")
			}
		})
	}
}

type projectRoundTrip func(*http.Request) (*http.Response, error)

func (f projectRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type transportCredentials struct {
	creds.Credentials
	transport http.RoundTripper
}

func (c transportCredentials) Kind() creds.Kind { return creds.KindAPIKey }

func (c transportCredentials) API(ctx context.Context) (*api.Client, error) {
	client := api.New("https://api.example.test", "fixture-key", "test")
	client.HTTP.Transport = c.transport
	creds.SetIdentity(ctx, client)
	return client, nil
}

func TestCreateImportDeadlineReusesPendingImport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Given: in-memory HTTP transport makes the long poll deterministic.
		imports := 0
		runtime := &Runtime{Credentials: transportCredentials{transport: projectRoundTrip(func(req *http.Request) (*http.Response, error) {
			body := `{"id":"img_pending","status":"building"}`
			switch req.URL.Path {
			case "/images":
				imports++
			case "/images/img_pending":
				assert.Equal(t, "ready", req.URL.Query().Get("wait"))
				<-req.Context().Done()
				return nil, req.Context().Err()
			default:
				t.Errorf("unexpected %s", req.URL.Path)
			}
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})}}
		c, err := runtime.Credentials.API(t.Context())
		require.NoError(t, err)
		ref := "python:3.12-slim"
		// When: repeat a pending import under fresh call budgets.
		for range 2 {
			ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
			start := time.Now()
			_, err := runtime.importImage(ctx, c, createInput{Image: &ref})
			cancel()
			// Then: the API's reused ID survives the exhausted wait; no create.
			var toolErr *ToolError
			require.ErrorAs(t, err, &toolErr)
			require.Equal(t, "IMAGE_IMPORTING", toolErr.Code)
			require.Contains(t, toolErr.Message, "img_pending")
			require.Contains(t, toolErr.Message, "building")
			require.Equal(t, 40*time.Second, time.Since(start))
		}
		require.Equal(t, 2, imports)
	})
}
