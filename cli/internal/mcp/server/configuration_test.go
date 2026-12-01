// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestOneSandboxOutsideProjectFailsConnectionWithProjectSelection(t *testing.T) {
	for _, transport := range []Transport{Stdio, HTTP} {
		t.Run(string(transport), func(t *testing.T) {
			// Given: the authenticated project cannot find this sandbox.
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch req.URL.Path {
				case "/sandboxes/s1":
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"source":"DAYTONA_API","code":"NOT_FOUND","message":"not found"}`)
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
			require.Contains(t, rpc.Message, "project-a")
			switch transport {
			case Stdio:
				require.Contains(t, rpc.Message, "--project")
			case HTTP:
				require.Contains(t, rpc.Message, "project=")
			}
		})
	}
}
