// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEphemeralListenerRequiresPublicURL(t *testing.T) {
	for _, listen := range []string{"127.0.0.1:0", "[::1]:0", ":0", "127.0.0.1:000"} {
		t.Run(listen, func(t *testing.T) {
			// Given.
			config := testConfig("https://api.example")
			config.Policy = PolicyConfig{Listen: listen}
			// When.
			handler, err := New(t.Context(), config)
			if handler != nil {
				defer handler.Close()
			}
			// Then.
			require.ErrorIs(t, err, ErrConfiguration)
		})
	}
}
