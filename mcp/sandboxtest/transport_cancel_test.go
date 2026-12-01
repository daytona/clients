// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestCancelledPreflightIsNotDelivered(t *testing.T) {
	for _, inProcess := range []bool{false, true} {
		t.Run(map[bool]string{false: "http", true: "in process"}[inProcess], func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			var transport sandboxtools.Daemon = d
			if inProcess {
				transport = d.InProcess()
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			request, err := http.NewRequestWithContext(ctx, "POST", "/files/folder?path=/workspace/new", nil)
			require.NoError(t, err)
			// When
			response, err := transport.Do(ctx, request, 1024, sandboxtools.DoOptions{})
			if response != nil {
				defer func() { require.NoError(t, response.Body.Close()) }()
			}
			// Then
			require.Nil(t, response)
			require.ErrorIs(t, err, context.Canceled)
			var outcome *sandboxtools.OutcomeError
			require.ErrorAs(t, err, &outcome)
			require.Equal(t, sandboxtools.NotDelivered, outcome.Delivery)
			require.Empty(t, d.Requests())
		})
	}
}
