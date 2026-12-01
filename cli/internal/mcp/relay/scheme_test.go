// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package relay_test

import (
	"testing"

	"github.com/daytona/clients/cli/internal/mcp/relay"
	"github.com/stretchr/testify/require"
)

func TestTransportAcceptsCaseInsensitiveBearerScheme(t *testing.T) {
	for _, scheme := range []string{"bearer", "BEARER", "bEaReR"} {
		t.Run(scheme, func(t *testing.T) {
			// Given.
			server, received := captureServer(t)
			client, err := relay.NewClient(server.Client(), configFor(t, server.URL))
			require.NoError(t, err)
			req := requestFor(t, server.URL+"/api-keys/current")
			req.Header.Set("Authorization", scheme+" fixture-token")
			// When.
			send(t, client, req)
			// Then: preserve the header whose exact bytes the MAC authenticates.
			got := <-received
			require.Equal(t, scheme+" fixture-token", got.Header.Get("Authorization"))
			require.NotEmpty(t, got.Header.Get("X-Daytona-Relay"))
		})
	}
}
