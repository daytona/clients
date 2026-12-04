// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListLimitDistinguishesOmittedFromZero(t *testing.T) {
	for _, test := range []struct {
		name    string
		args    map[string]any
		want    string
		invalid bool
	}{
		{"omitted", map[string]any{}, "20", false},
		{"zero", map[string]any{"limit": 0}, "", true},
		{"negative", map[string]any{"limit": -1}, "", true},
		{"above maximum", map[string]any{"limit": 51}, "", true},
		{"minimum", map[string]any{"limit": 1}, "1", false},
		{"maximum", map[string]any{"limit": 50}, "50", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given: any accepted limit is observable on the API request.
			var calls atomic.Int32
			runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
				calls.Add(1)
				assert.Equal(t, test.want, req.URL.Query().Get("limit"))
				_, _ = io.WriteString(w, `{"sandboxes":[],"total":0,"total_relation":"eq"}`)
			})
			client, definitions := projectClient(t, runtime)
			// When.
			result := callProject(t, client, definitions["sandbox_list"], test.args)
			// Then.
			require.Equal(t, test.invalid, result.IsError)
			if test.invalid {
				require.Zero(t, calls.Load())
			} else {
				require.EqualValues(t, 1, calls.Load())
			}
		})
	}
}
