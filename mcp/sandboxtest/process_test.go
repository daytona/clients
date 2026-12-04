// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func jsonRequest(t *testing.T, target, body string) *http.Request {
	t.Helper()
	request := httptest.NewRequestWithContext(t.Context(), "POST", target, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return request
}

func TestCreateProcessReturnsRunningRecordAndInlineLogs(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	request := jsonRequest(t, "/processes?waitMs=1&logs=base64", `{"kind":"exec","shellCommand":"example","keepLogs":"until_cleanup","cwd":"/workspace"}`)
	// When
	response := exchange(t, d, request)
	// Then
	require.Equal(t, http.StatusCreated, response.status)
	var created struct {
		sandboxtest.Process
		Logs struct {
			Frames []json.RawMessage `json:"frames"`
			EOF    bool              `json:"eof"`
		} `json:"logs"`
	}
	require.NoError(t, json.Unmarshal(response.body, &created))
	require.NotEmpty(t, created.ID)
	require.Equal(t, "running", created.State)
	require.Equal(t, "until_cleanup", created.KeepLogs)
	require.Equal(t, "/workspace", created.Cwd)
	require.Equal(t, "example", created.ShellCommand)
	require.Empty(t, created.Logs.Frames)
	require.False(t, created.Logs.EOF)
}

func TestProcessSignalsEnforceDaemonSemantics(t *testing.T) {
	for _, test := range []struct {
		name    string
		process sandboxtest.Process
		body    string
		status  int
	}{
		{name: "prefixed", body: `{"signal":"SIGTERM"}`, status: 204},
		{name: "default", body: `{}`, status: 204},
		{name: "bare", body: `{"signal":"TERM"}`, status: 400},
		{name: "unknown", body: `{"signal":"SIGUNKNOWN"}`, status: 400},
		{name: "bad escalation", body: `{"signal":"SIGTERM","escalateTo":"KILL"}`, status: 400},
		{name: "terminal", process: sandboxtest.Process{State: "terminal"}, body: `{"signal":"SIGKILL"}`, status: 409},
		{name: "pending pid", process: sandboxtest.Process{State: "starting"}, body: `{"signal":"SIGTERM"}`, status: 409},
		{name: "protected", process: sandboxtest.Process{System: true}, body: `{"signal":"SIGTERM"}`, status: 403},
		{name: "code interrupt", process: sandboxtest.Process{Kind: "code", SessionID: "kernel"}, body: `{"signal":"SIGINT"}`, status: 204},
		{name: "code term", process: sandboxtest.Process{Kind: "code", SessionID: "kernel"}, body: `{"signal":"SIGTERM"}`, status: 400},
		{name: "code starting", process: sandboxtest.Process{Kind: "code"}, body: `{"signal":"SIGINT"}`, status: 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			id := d.PutProcess(test.process)
			// When
			response := exchange(t, d, jsonRequest(t, "/processes/"+id+"/signals", test.body))
			// Then
			require.Equal(t, test.status, response.status)
			if test.status == http.StatusNoContent {
				require.Empty(t, response.body)
				process, found := d.Process(id)
				require.True(t, found)
				require.Equal(t, "terminal", process.State)
				require.Equal(t, "signaled", process.Reason)
			}
		})
	}
}

func TestProcessListNameFilterFindsTerminalRecords(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{Name: "job", Kind: "exec"})
	d.PutProcess(sandboxtest.Process{Name: "other"})
	d.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes?name=job&kind=exec&state=terminal", nil))
	alias := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/job", nil))
	// Then
	require.Equal(t, http.StatusOK, response.status)
	var list struct {
		Items []sandboxtest.Process `json:"items"`
	}
	require.NoError(t, json.Unmarshal(response.body, &list))
	require.Len(t, list.Items, 1)
	require.Equal(t, id, list.Items[0].ID)
	require.Equal(t, http.StatusNotFound, alias.status)
}

func TestDeleteProcessPurgesRecordAndLogs(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	id := d.PutProcess(sandboxtest.Process{KeepLogs: "until_cleanup"})
	d.AppendLog(id, sandboxtest.LogFrame{Data: []byte("output")})
	d.FinishProcess(id, sandboxtest.ExitResult{Reason: "exited"})
	// When
	deleted := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "DELETE", "/processes/"+id, nil))
	record := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id, nil))
	logs := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/processes/"+id+"/logs", nil))
	// Then
	require.Equal(t, http.StatusNoContent, deleted.status)
	require.Empty(t, deleted.body)
	require.Equal(t, http.StatusNotFound, record.status)
	require.Equal(t, http.StatusNotFound, logs.status)
}

func TestCreateProcessChecksBodyAndWorkingDirectory(t *testing.T) {
	for _, test := range []struct {
		name   string
		body   string
		status int
	}{
		{name: "missing command", body: `{}`, status: 400},
		{name: "two commands", body: `{"argv":["x"],"shellCommand":"x"}`, status: 400},
		{name: "unknown field", body: `{"shellCommand":"x","unexpected":true}`, status: 422},
		{name: "wrong type", body: `{"shellCommand":1}`, status: 422},
		{name: "missing cwd", body: `{"shellCommand":"x","cwd":"/missing"}`, status: 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			// When
			response := exchange(t, d, jsonRequest(t, "/processes", test.body))
			// Then
			require.Equal(t, test.status, response.status)
		})
	}
}
