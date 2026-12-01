// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestImageSlots_whenCanceledWithCapacity(t *testing.T) {
	// Given
	state := NewState(StateConfig{})
	defer state.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// When
	for range 100 {
		release, err := state.imageSlot(ctx)
		if release != nil {
			release()
		}
		// Then
		require.Error(t, err)
	}
}
