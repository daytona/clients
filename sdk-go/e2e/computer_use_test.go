// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e_test

import (
	"errors"
	"testing"
	"time"

	daytona "go.daytona.com/sdk/v2"

	"github.com/stretchr/testify/require"
)

func TestComputerUseDesktop(t *testing.T) {
	// Given
	client := newToolboxClient(t)
	ctx := testContext(t)
	id := rawSandbox(t, uniqueName(t, "gosdk-computeruse"))
	sandbox, err := client.Get(ctx, id, nil)
	require.NoError(t, err)
	desktop := sandbox.ComputerUse()
	// When
	_, startErr := desktop.Start(ctx, nil)
	// Then
	if errors.Is(startErr, daytona.ErrAddonUnavailable) ||
		errors.Is(startErr, daytona.ErrUnsupportedOperation) ||
		errors.Is(startErr, daytona.ErrNotSupported) {
		t.Skipf("default sandbox image does not support the desktop addon: %v", startErr)
	}
	require.NoError(t, startErr)

	t.Run("status", func(t *testing.T) {
		status, statusErr := desktop.Status(ctx)
		require.NoError(t, statusErr)
		require.Equal(t, daytona.ComputerUseDesktopReady, status.Desktop)
	})
	t.Run("mouse", func(t *testing.T) {
		point := daytona.ComputerUsePoint{X: 10, Y: 20}
		moved, moveErr := desktop.Mouse().Move(ctx, point)
		require.NoError(t, moveErr)
		require.Equal(t, point, *moved)
	})
	t.Run("mouse hold", func(t *testing.T) {
		start := daytona.ComputerUsePoint{X: 30, Y: 40}
		pressed, downErr := desktop.Mouse().Down(ctx, &daytona.ComputerUseMouseButtonOptions{Position: &start})
		require.NoError(t, downErr)
		require.Equal(t, start, *pressed)
		end := daytona.ComputerUsePoint{X: 60, Y: 80}
		_, moveErr := desktop.Mouse().Move(ctx, end)
		require.NoError(t, moveErr)
		released, upErr := desktop.Mouse().Up(ctx, nil)
		require.NoError(t, upErr)
		require.Equal(t, end, *released)
	})
	t.Run("mouse click count, modifiers and horizontal scroll", func(t *testing.T) {
		point := daytona.ComputerUsePoint{X: 10, Y: 20}
		shift := []daytona.ComputerUseKeyboardModifier{daytona.ComputerUseModifierShift}
		_, clickErr := desktop.Mouse().Click(ctx, point, &daytona.ComputerUseClickOptions{Clicks: 3, Modifiers: shift})
		require.NoError(t, clickErr)
		scrolled, scrollErr := desktop.Mouse().Scroll(ctx,
			daytona.ComputerUseScroll{Position: point, Direction: daytona.ComputerUseScrollLeft},
			&daytona.ComputerUseScrollOptions{Modifiers: shift})
		require.NoError(t, scrollErr)
		require.True(t, scrolled.Success)
	})
	t.Run("keyboard", func(t *testing.T) {
		require.NoError(t, desktop.Keyboard().Hotkey(ctx, "ctrl+l"))
	})
	t.Run("keyboard hold", func(t *testing.T) {
		require.NoError(t, desktop.Keyboard().Down(ctx, "shift"))
		require.NoError(t, desktop.Keyboard().Up(ctx, "shift"))
	})
	t.Run("screenshot", func(t *testing.T) {
		image, imageErr := desktop.Screen().Screenshot(ctx, nil)
		require.NoError(t, imageErr)
		require.NotEmpty(t, image.Data)
	})
	t.Run("display", func(t *testing.T) {
		displays, displayErr := desktop.Displays().Info(ctx)
		require.NoError(t, displayErr)
		require.NotEmpty(t, displays)
	})
	t.Run("processes", func(t *testing.T) {
		processes, processErr := desktop.Addons().Status(ctx)
		require.NoError(t, processErr)
		require.NotEmpty(t, processes)
	})
	t.Run("accessibility", func(t *testing.T) {
		tree, treeErr := desktop.A11y().Tree(ctx, daytona.ComputerUseA11yScopeAll, nil)
		require.NoError(t, treeErr)
		require.NotEmpty(t, tree.Root.ID)
	})
	t.Run("recording", func(t *testing.T) {
		recording, recordErr := desktop.Recordings().Start(ctx, nil)
		require.NoError(t, recordErr)
		t.Cleanup(func() { require.NoError(t, desktop.Recordings().Delete(ctx, recording.ID)) })
		// A recording stopped within its first moments has no file: the
		// daemon reports it failed and its download is 404 (seen live).
		time.Sleep(2 * time.Second)
		stopped, stopErr := desktop.Recordings().Stop(ctx, recording.ID)
		require.NoError(t, stopErr)
		require.Equal(t, "completed", stopped.Status)
		data, downloadErr := desktop.Recordings().Download(ctx, recording.ID, nil)
		require.NoError(t, downloadErr)
		require.NotEmpty(t, data)
	})
	t.Run("restart", func(t *testing.T) {
		restarted, restartErr := desktop.Restart(ctx, nil)
		require.NoError(t, restartErr)
		require.Equal(t, daytona.ComputerUseDesktopReady, restarted.Desktop)
	})
	t.Run("stop", func(t *testing.T) {
		_, stopErr := desktop.Stop(ctx)
		require.NoError(t, stopErr)
	})
}
