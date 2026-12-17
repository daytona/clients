// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestIncompatibleWriteScopeNamesTransportInputs(t *testing.T) {
	for _, transport := range []Transport{Stdio, HTTP} {
		t.Run(string(transport), func(t *testing.T) {
			// Given.
			s := New(Options{Transport: transport, Sandbox: "s1", APIWrites: true})
			st, ct := mcp.NewInMemoryTransports()
			ss, err := s.Connect(t.Context(), st, nil)
			require.NoError(t, err)
			defer ss.Close()
			client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
			// When.
			_, err = client.Connect(t.Context(), ct, nil)
			// Then.
			var rpc *jsonrpc.Error
			require.ErrorAs(t, err, &rpc)
			require.EqualValues(t, ConfigurationErrorCode, rpc.Code)
			switch transport {
			case Stdio:
				require.Contains(t, rpc.Message, "--api-writes")
				require.Contains(t, rpc.Message, "--sandbox")
			case HTTP:
				require.Contains(t, rpc.Message, "api_writes")
				require.False(t, strings.Contains(rpc.Message, "--sandbox"))
			}
		})
	}
}

func TestNoAPINamesTransportInputsWhenCombinedWithItsOpposites(t *testing.T) {
	for _, transport := range []Transport{Stdio, HTTP} {
		for _, options := range []Options{{Sandbox: "s1", NoAPI: true}, {APIWrites: true, NoAPI: true}} {
			t.Run(fmt.Sprintf("%s/sandbox=%q/writes=%t", transport, options.Sandbox, options.APIWrites), func(t *testing.T) {
				// Given.
				options.Transport = transport
				s := New(options)
				st, ct := mcp.NewInMemoryTransports()
				ss, err := s.Connect(t.Context(), st, nil)
				require.NoError(t, err)
				defer ss.Close()
				client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
				// When.
				_, err = client.Connect(t.Context(), ct, nil)
				// Then.
				var rpc *jsonrpc.Error
				require.ErrorAs(t, err, &rpc)
				require.EqualValues(t, ConfigurationErrorCode, rpc.Code)
				switch transport {
				case Stdio:
					require.Contains(t, rpc.Message, "--no-api")
				case HTTP:
					require.Contains(t, rpc.Message, "api=0")
					require.NotContains(t, rpc.Message, "--no-api")
				}
			})
		}
	}
}

func TestOneSandboxOutsideProjectFailsConnectionWithProjectSelection(t *testing.T) {
	for _, transport := range []Transport{Stdio, HTTP} {
		t.Run(string(transport), func(t *testing.T) {
			for _, status := range []int{http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden, http.StatusServiceUnavailable} {
				t.Run(http.StatusText(status), func(t *testing.T) {
					// Given: the authenticated project cannot find this sandbox.
					upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						switch req.URL.Path {
						case "/sandboxes/s1":
							w.WriteHeader(status)
							_, _ = fmt.Fprintf(w, `{"source":"DAYTONA_API","message":%q}`, http.StatusText(status))
						case "/regions":
							_, _ = io.WriteString(w, `{"regions":[]}`)
						default:
							t.Errorf("unexpected request %s", req.URL.Path)
							w.WriteHeader(http.StatusInternalServerError)
						}
					}))
					defer upstream.Close()
					releases := &ResultReleases{}
					defer releases.Close()
					s := New(Options{Credentials: modeProfile(t, upstream.URL), Transport: transport,
						Project: creds.Project{ID: "project-a", Name: "Project A"}, Sandbox: "s1", Results: releases})
					st, ct := mcp.NewInMemoryTransports()
					ss, err := s.Connect(t.Context(), st, nil)
					require.NoError(t, err)
					defer ss.Close()
					client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)

					// When.
					_, err = client.Connect(t.Context(), ct, nil)

					// Then.
					var rpc *jsonrpc.Error
					require.ErrorAs(t, err, &rpc)
					require.EqualValues(t, ConfigurationErrorCode, rpc.Code)
					if status == http.StatusNotFound {
						require.Contains(t, rpc.Message, "was not found")
					} else {
						require.NotContains(t, rpc.Message, "was not found")
						require.Contains(t, rpc.Message, http.StatusText(status))
					}
					// Only an answer about the sandbox points at the project.
					hint := "project="
					if transport == Stdio {
						hint = "--project"
					}
					aboutSandbox := status == http.StatusNotFound || status == http.StatusForbidden
					require.Equal(t, aboutSandbox, strings.Contains(rpc.Message, "project-a"), rpc.Message)
					require.Equal(t, aboutSandbox, strings.Contains(rpc.Message, hint), rpc.Message)
				})
			}
		})
	}
}

func TestOneSandboxWithAnUnreachableAPIReportsTheFailureNotTheProject(t *testing.T) {
	// Given: an API that refuses connections.
	upstream := httptest.NewServer(http.NotFoundHandler())
	unreachable := upstream.URL
	upstream.Close()
	releases := &ResultReleases{}
	defer releases.Close()
	s := New(Options{Credentials: modeProfile(t, unreachable), Transport: Stdio, Sandbox: "s1", Results: releases})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	require.NoError(t, err)
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	// When.
	_, err = client.Connect(t.Context(), ct, nil)
	// Then: the connection failure is named, without a project to change.
	var rpc *jsonrpc.Error
	require.ErrorAs(t, err, &rpc)
	require.EqualValues(t, ConfigurationErrorCode, rpc.Code)
	require.Contains(t, rpc.Message, "sandbox s1 could not be resolved: ")
	require.NotContains(t, rpc.Message, "project")
}
