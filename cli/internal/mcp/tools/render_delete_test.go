// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/stretchr/testify/require"
)

func TestDeleteRetryHintRequiresTransitionConflict(t *testing.T) {
	for _, test := range []struct {
		code  string
		retry bool
	}{
		{"CONFLICT", false},
		{"SANDBOX_TRANSITION_IN_PROGRESS", true},
	} {
		t.Run(test.code, func(t *testing.T) {
			// Given: both conflicts have the same HTTP method and status.
			err := &api.APIError{Status: http.StatusConflict, Method: http.MethodDelete, Code: test.code}
			// When.
			_, _, hint := apiErrorText(err)
			// Then: only the transient refusal advises repeating the delete.
			if test.retry {
				require.NotEmpty(t, hint)
			} else {
				require.Empty(t, hint)
			}
		})
	}
}
