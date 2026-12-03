// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package daytona

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newPTYLiveSandbox(t *testing.T) *Sandbox {
	t.Helper()
	if os.Getenv("DAYTONA_API_KEY") == "" {
		t.Skip("DAYTONA_API_KEY is not set")
	}
	client, err := New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, client.Close()) })
	name := "gosdk-pty-" + strings.ToLower(rand.Text()[:10])
	createCtx, cancelCreate := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancelCreate()
	// Create hands back the sandbox however its wait ends, so the cleanup is
	// registered first and the start is waited for explicitly, with a
	// context of its own so both budgets apply in full.
	sandbox, err := client.Create(createCtx, "", &CreateOptions{
		Name: name, Labels: map[string]string{"purpose": "gosdk-e2e"}, Wait: 2 * time.Minute,
	})
	if sandbox != nil {
		t.Cleanup(func() {
			cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
			defer cleanupCancel()
			require.NoError(t, sandbox.Delete(cleanupCtx, &LifecycleWaitOptions{Timeout: time.Minute}))
		})
	}
	require.NoError(t, err)
	if sandbox.State() != SandboxStateStarted {
		waitCtx, cancelWait := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancelWait()
		require.NoError(t, sandbox.Wait(waitCtx, &WaitOptions{Timeout: 2 * time.Minute}))
	}
	require.Equal(t, SandboxStateStarted, sandbox.State())
	return sandbox
}

func TestPTYLive_whenCreatingAndReconnecting(t *testing.T) {
	// Given
	sandbox := newPTYLiveSandbox(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	connection, err := sandbox.PTY().Create(ctx, "", &PTYOptions{Tag: "pty-live"})
	require.NoError(t, err)
	defer func() { require.NoError(t, connection.Close()) }()
	id := connection.Handle().ID()
	// When: send a command whose literal input does not contain its expected output.
	_, err = connection.Write([]byte("printf '\\160\\164\\171\\055\\157\\153\\012'\n"))
	require.NoError(t, err)
	var output strings.Builder
	buffer := make([]byte, 4096)
	for !strings.Contains(output.String(), "pty-ok") {
		n, readErr := connection.Read(buffer)
		require.NoError(t, readErr)
		output.Write(buffer[:n])
	}
	// Then
	require.Contains(t, output.String(), "pty-ok")
	require.NoError(t, connection.Resize(ctx, TerminalSize{Cols: 110, Rows: 35}))
	page, err := sandbox.PTY().List(ctx)
	require.NoError(t, err)
	found := false
	for _, item := range page.Items {
		if item.ID == id {
			found = true
			require.Equal(t, ProcessKindPTY, item.Kind)
		}
	}
	require.True(t, found)
	require.NoError(t, connection.Close())
	reconnected, err := sandbox.PTY().Connect(ctx, id)
	require.NoError(t, err)
	require.Equal(t, id, reconnected.Handle().ID())
	require.NoError(t, reconnected.Close())
	require.NoError(t, sandbox.PTY().Delete(ctx, id))
}
