// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessOutput_whenCursorExpiredHasWrongStatusReturnsError(t *testing.T) {
	for _, status := range []int{400, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			// Given
			guest := &daemonError{Status: status, Code: "CURSOR_EXPIRED", FirstAvailableCursor: "floor"}
			calls := 0
			c := &call{env: Env{Daemon: infoDaemon{read: func(context.Context, DoOptions) (*http.Response, error) {
				calls++
				return nil, guest
			}}}}
			output := processOutput{cursor: logCursor{Version: 1, Mode: "next"}}
			// When
			err := output.fetchPage(t.Context(), c, "process")
			// Then
			require.ErrorIs(t, err, guest)
			require.Equal(t, 1, calls)
		})
	}
}
