// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"sync"
	"time"

	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

// withProgress covers preparation and API waits between module runs. The
// module owns progress during its own daemon waits; each phase joins its ticker.
func withProgress[T any](ctx context.Context, progress sandboxtools.ProgressFunc, action func(context.Context) (T, error)) (T, error) {
	if progress == nil {
		return action(ctx)
	}
	progressContext, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-progressContext.Done():
				return
			case <-ticker.C:
				progress(progressContext, 0, "Waiting for the sandbox")
			}
		}
	})
	defer func() { cancel(); wg.Wait() }()
	return action(ctx)
}
