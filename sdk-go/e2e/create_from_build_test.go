// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	daytona "go.daytona.com/sdk/v2"
)

func TestCreateFromBuild(t *testing.T) {
	// Given a tiny Python image build and a labelled sandbox.
	client := newBuildClient(t)
	ctx := testContext(t)
	name := uniqueName(t, "gosdk-e2e-build-create")
	// An anonymous build reuses any image of identical content in the project,
	// a named one included, so a fixed recipe could hand this test an image that
	// another run owns and still uses. The ENV layer makes the image its own.
	builder := daytona.NewImageBuilder(smokeImage()).PipInstall("six==1.17.0").Env("GOSDK_E2E_BUILD", name)

	// When building and booting with separate readiness and create budgets.
	sandbox, err := client.CreateFromBuild(ctx, builder, &daytona.CreateFromBuildOptions{
		CreateOptions: daytona.CreateOptions{
			Name: name, Labels: map[string]string{labelKey: labelValue},
			Wait: time.Minute,
		},
		BuildTimeout: 4 * time.Minute, IdleExpiry: time.Hour,
	})
	if sandbox != nil {
		// Cleanup registration is LIFO: delete the sandbox before its image.
		if image := sandbox.Info().Image; image != nil {
			cleanupBuiltImage(t, client, image.ID)
		}
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			require.NoError(t, sandbox.Delete(cleanupCtx, nil))
		})
	} else {
		var failure *daytona.ImageBuildFailedError
		if errors.As(err, &failure) {
			cleanupBuiltImage(t, client, failure.ImageID)
		}
	}
	require.NoError(t, err)
	require.NotNil(t, sandbox.Info().Image)
	require.Equal(t, daytona.SandboxStateStarted, sandbox.State())

	// Then the sandbox runs the package installed by the build.
	t.Run("toolbox", func(t *testing.T) {
		requireToolbox(t)
		result, execErr := sandbox.Exec(ctx, `python3 -c "import six; print(six.__version__)"`, nil)
		require.NoError(t, execErr)
		require.Equal(t, "1.17.0\n", result.Stdout)
		require.NotNil(t, result.ExitCode)
		require.Zero(t, *result.ExitCode)
	})
}

// cleanupBuiltImage deletes the anonymous image CreateFromBuild built. A named
// image is one the build reused, not one it made: it belongs to another test
// or run, which may still use it, so it is logged and left in place, as is an
// image it cannot read (the build's IdleExpiry removes one of its own).
func cleanupBuiltImage(t *testing.T, client *daytona.Client, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	image, err := client.Images().Get(ctx, id, nil)
	switch {
	case errors.Is(err, daytona.ErrNotFound):
	case err != nil:
		// Ownership unknown: an anonymous image of this test expires on its own.
		t.Logf("leaving image %s in place: could not read it to confirm it is this test's: %v", id, err)
	case image.Name != "":
		t.Logf("leaving image %s (%s) in place: not built by this test", id, image.Name)
	default:
		cleanupImage(t, client, id)
	}
}
