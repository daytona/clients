// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func newSandboxCreateWindowsCommand() *cobra.Command {
	return newCreateSurfaceCommand(createSurface{
		use: "create-windows", short: "Create a Windows sandbox from an image",
		long: "Create a Windows sandbox from a Windows image name or img_… id (POST /sandboxes/windows). The SDK twin is create_windows(image, …).\n" +
			"Windows sandboxes must be enabled for the organization (otherwise the API answers 403 FEATURE_NOT_ENABLED, exit 4).\n" +
			"Stop, start and the stop lifecycle action need --persistent. The pause lifecycle action also needs Windows pause enabled for the organization.\n" +
			"An operation a Windows sandbox does not support is refused with 409 NOT_SUPPORTED_FOR_CLASS (exit 6).\n" +
			"Examples:\n" +
			"  daytona sandbox create-windows --image WINDOWS_IMAGE\n" +
			"  daytona sandbox create-windows --image WINDOWS_IMAGE --cpu 2 --memory 8192 --persistent\n" +
			"  daytona sandbox create-windows --image WINDOWS_IMAGE --block-all --allow-cidr 203.0.113.0/24",
		path: "/sandboxes/windows", windows: true, resources: true, burst: true, secrets: true, spot: true, networkPolicy: true,
		decode: decodeAndCreate[gen.CreateWindowsSandboxRequest],
		keys:   input.CheckKeysFor[gen.CreateWindowsSandboxRequest],
	})
}

func windowsCreateLifecycleFlags(f *pflag.FlagSet, flags *sandboxCreateFlags) {
	f.StringVar(&flags.onLifecycleTTL, "on-lifecycle-timeout", "", "action when --lifecycle-timeout elapses: delete, or stop/pause with --persistent (pause where enabled for the organization)")
	f.StringVar(&flags.onIdleTimeout, "on-idle-timeout", "", "action when --idle-timeout elapses: delete, or stop/pause with --persistent (pause where enabled for the organization)")
	flagPlaceholder(f, "on-lifecycle-timeout", "ACTION")
	flagPlaceholder(f, "on-idle-timeout", "ACTION")
}
