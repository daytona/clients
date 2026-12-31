// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e_test

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	daytona "go.daytona.com/sdk/v2"
)

func TestWindowsCloud(t *testing.T) {
	image := os.Getenv("SMOKE_WINDOWS_IMAGE")
	if image == "" {
		t.Skip("SMOKE_WINDOWS_IMAGE is not set")
	}
	client := newClient(t)
	// testContext's five minutes would cut the 15-minute create wait short.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
	defer cancel()

	// Given: a Windows sandbox, where the account can create one.
	sandbox, err := client.CreateWindows(ctx, image, &daytona.CreateWindowsOptions{
		Name: uniqueName(t, "gosdk-windows"), Labels: map[string]string{labelKey: labelValue}, Wait: 15 * time.Minute,
	})
	if sandbox != nil {
		lifecycleCleanup(ctx, t, sandbox)
	}
	require.NoError(t, skipIfServerLacks(t, err, "create a Windows sandbox"))
	require.Equal(t, daytona.SandboxStateStarted, sandbox.State())
	require.NoError(t, sandbox.Refresh(ctx))
	require.Equal(t, daytona.SandboxClassWindows, sandbox.Info().Class)

	requireToolbox(t)
	// When
	result, err := sandbox.Process().Run(ctx, "echo daytona-windows", nil)
	// Then
	require.NoError(t, err)
	require.Contains(t, result.Output, "daytona-windows")
}
