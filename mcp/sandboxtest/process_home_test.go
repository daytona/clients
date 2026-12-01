// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestProcessDefaultDirectoryFallsBackWhenHomeUnavailable(t *testing.T) {
	for _, test := range []struct {
		name string
		home string
		cwd  string
	}{
		{"existing home", "/root", "/root"},
		{"unset home", "", "/workspace"},
		{"missing home", "/missing", "/workspace"},
		{"file home", "/home-file", "/workspace"},
		{"invalid home", "relative", "/workspace"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.PutFile("/home-file", []byte("not a directory"))
			d.SetInfo(sandboxtest.Info{WorkDir: "/workspace", UserHomeDir: test.home})
			// When
			response := exchange(t, d, jsonRequest(t, "/processes", `{"shellCommand":"x"}`))
			// Then
			require.Equal(t, 201, response.status)
			var process sandboxtest.Process
			require.NoError(t, json.Unmarshal(response.body, &process))
			require.Equal(t, test.cwd, process.Cwd)
		})
	}
}

func TestProcessExplicitMissingDirectoryDoesNotFallBack(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	// When
	response := exchange(t, d, jsonRequest(t, "/processes", `{"shellCommand":"x","cwd":"/missing"}`))
	// Then
	require.Equal(t, 400, response.status)
}
