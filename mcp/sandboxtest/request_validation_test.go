// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestTruncatedUploadPreservesDestination(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.PutFile("/workspace/a", []byte("original"))
	complete := uploadRequest(t, "/files/upload?path=/workspace/a&atomic=true", oneFile("replacement"))
	body, err := io.ReadAll(io.LimitReader(complete.Body, 4096))
	require.NoError(t, err)
	require.NoError(t, complete.Body.Close())
	truncated := httptest.NewRequestWithContext(t.Context(), "POST", complete.URL.String(), bytes.NewReader(body[:len(body)-10]))
	truncated.Header = complete.Header.Clone()
	// When
	response := exchange(t, d, truncated)
	// Then
	require.Equal(t, http.StatusBadRequest, response.status)
	require.Equal(t, []byte("original"), d.File("/workspace/a"))
}

func TestContractRejectsUnknownQueryBodyAndMethod(t *testing.T) {
	for _, test := range []struct {
		name   string
		method string
		target string
		body   string
		status int
	}{
		{name: "query", method: "GET", target: "/files?offset=1", status: 400},
		{name: "download range query", method: "GET", target: "/files/download?path=/workspace/a&range=1-2", status: 400},
		{name: "body", method: "GET", target: "/info", body: "{}", status: 400},
		{name: "method", method: "POST", target: "/info", status: 404},
		{name: "route", method: "GET", target: "/unknown", status: 404},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			req := httptest.NewRequestWithContext(t.Context(), test.method, test.target, bytes.NewBufferString(test.body))
			// When
			response := exchange(t, d, req)
			// Then
			require.Equal(t, test.status, response.status)
			var envelope struct {
				Source string `json:"source"`
				Code   string `json:"code"`
			}
			require.NoError(t, json.Unmarshal(response.body, &envelope))
			require.Equal(t, "DAYTONA_DAEMON", envelope.Source)
			require.NotEmpty(t, envelope.Code)
		})
	}
}

func TestFileRoutesDistinguishMissingAndRelativePaths(t *testing.T) {
	for _, test := range []struct {
		query string
		code  string
	}{
		{query: "", code: "BAD_REQUEST"},
		{query: "?path=", code: "INVALID_FILE_PATH"},
		{query: "?path=relative", code: "INVALID_FILE_PATH"},
	} {
		t.Run(test.query, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			req := httptest.NewRequestWithContext(t.Context(), "GET", "/files/download"+test.query, nil)
			// When
			response := exchange(t, d, req)
			// Then
			require.Equal(t, http.StatusBadRequest, response.status)
			var envelope struct {
				Code string `json:"code"`
			}
			require.NoError(t, json.Unmarshal(response.body, &envelope))
			require.Equal(t, test.code, envelope.Code)
		})
	}
}
