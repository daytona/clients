// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestInstructionsOpeningFitsTruncatedClientDisplay(t *testing.T) {
	// Given / When: clients may keep only the opening paragraph.
	opening, _, _ := strings.Cut(Instructions, "\n\n")
	// Then: test the size contract, not the prose.
	require.LessOrEqual(t, utf8.RuneCountInString(opening), 512)
}

func TestConfigurationErrorUsesHTTP200AndApplicationCode(t *testing.T) {
	// Given.
	server := New(Options{ConfigurationError: "api_writes cannot accompany sandbox"})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	for _, method := range []string{"initialize", "tools/list", "server/discover"} {
		t.Run(method, func(t *testing.T) {
			request := []byte(`{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"}},"protocolVersion":"2026-07-28","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
			version := "2026-07-28"
			if method == "initialize" {
				// The stateless revision replaces initialize with discover.
				version = "2025-11-25"
				request = []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`)
			}
			req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", bytes.NewReader(request))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Mcp-Protocol-Version", version)
			req.Header.Set("Mcp-Method", method)
			rec := httptest.NewRecorder()
			// When.
			handler.ServeHTTP(rec, req)
			// Then.
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			data, err := io.ReadAll(rec.Result().Body)
			require.NoError(t, err)
			if strings.Contains(string(data), "data: ") {
				_, body, _ := strings.Cut(string(data), "data: ")
				data = []byte(strings.SplitN(body, "\n", 2)[0])
			}
			var response struct {
				Error struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			require.NoError(t, json.Unmarshal(data, &response), string(data))
			require.Equal(t, ConfigurationErrorCode, response.Error.Code)
		})
	}
}
