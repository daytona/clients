// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSandboxGet_displaysWakeOnRequest_whenPresent(t *testing.T) {
	for _, output := range []string{"json", "table"} {
		for _, value := range []string{"true", "false"} {
			t.Run(output+value, func(t *testing.T) {
				// Given
				id := "11111111-1111-1111-1111-111111111111"
				detail := strings.Replace(sandboxDetailFixture(id, "linux", "running"), `"wake_on_request":false`, `"wake_on_request":`+value, 1)
				// When
				out, _, err := runCLIWithOutput(t, output, []string{"sandbox", "get", id}, []expectedRequest{
					{method: http.MethodGet, path: "/sandboxes/" + id, status: 200, response: detail},
				})
				// Then
				require.NoError(t, err)
				if output == "json" {
					require.JSONEq(t, detail, out)
				} else {
					require.Contains(t, out, "lifecycle_policy.wake_on_request")
					require.Contains(t, out, value)
				}
			})
		}
	}
}
