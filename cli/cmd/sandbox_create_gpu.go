// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// gpuTypes are the GPU types completion offers; --gpu-type accepts any name
// and the API validates it.
var gpuTypes = []string{"gb10", "h100"}

func newSandboxCreateGpuCommand() *cobra.Command {
	return newCreateSurfaceCommand(createSurface{
		use: "create-gpu <image>", short: "Create a GPU sandbox from an image",
		long: "Create a sandbox with GPUs passed through, from a registered image name or img_… id (POST /sandboxes/gpu). The SDK twin is create_gpu(image, …).\n" +
			"GPU sandboxes must be enabled for the organization (otherwise the API answers 403 FEATURE_NOT_ENABLED, exit 4). They are never persistent: stop, start, pause and resume do not apply, the only lifecycle action is delete, and a GPU sandbox cannot be forked. Delete it when you are done with it.\n" +
			"--gpu-type lists the GPU types in order of preference: gb10 (a whole NVIDIA DGX Spark), h100, or any other type name, sent as given; without it the platform picks its default type. The API validates the types and the count, and names the valid values when it refuses one.\n" +
			"A gb10 create takes --gpu-count 1, an image imported from a registry, and no other type beside gb10, and takes no --env, --secret, --user, --port or --volume yet. A DGX Spark runs one sandbox at a time: when every Spark in the region holds one, the create is refused with 503 SERVICE_UNAVAILABLE; retry after one is deleted.\n" +
			"--spot uses discounted interruptible capacity: a spot GPU sandbox is deleted without notice when an on-demand GPU sandbox needs its GPUs, and its spot_evicted_at then records when. It is not available with --gpu-type gb10. A spot create never waits for GPU capacity: when no GPU machine in the region can take it now, it is refused with 503 SERVICE_UNAVAILABLE.\n" +
			"The sandbox detail shows the class the platform reports (gpu, or linux for a DGX Spark sandbox) and gpu_count.\n" +
			"Examples:\n" +
			"  daytona sandbox create-gpu cuda-image --gpu-type h100 --gpu-count 2\n" +
			"  daytona sandbox create-gpu cuda-image --gpu-type gb10\n" +
			"  daytona sandbox create-gpu cuda-image --gpu-type h100 --spot\n" +
			"  daytona sandbox create-gpu cuda-image --gpu-type h100 --lifecycle-timeout 2h --on-lifecycle-timeout delete",
		path: "/sandboxes/gpu", gpu: true, resources: true, burst: true, user: true, volumes: true, secrets: true, spot: true, networkPolicy: true,
		decode: decodeAndCreate[gen.CreateGpuSandboxRequest],
		keys:   input.CheckKeysFor[gen.CreateGpuSandboxRequest],
	})
}

// setGpuCreateFields sets the image (the positional argument wins over the
// body's), the GPU types and the GPU count. Only blank type names and a null
// count are refused locally; the API owns the type names and the count.
func setGpuCreateFields(cmd *cobra.Command, body input.Body, flags sandboxCreateFlags) error {
	body.Set("image", flags.image)
	if value, ok := body["gpu_type"]; ok && value == nil {
		delete(body, "gpu_type") // null and absent both mean the platform's default type
	}
	if cmd.Flags().Changed("gpu-type") {
		if len(flags.gpuTypes) == 0 {
			return cerr.Usage("--gpu-type must not be blank").WithHint("omit it for the platform's default GPU type")
		}
		for _, name := range flags.gpuTypes {
			if strings.TrimSpace(name) == "" {
				return cerr.Usage("--gpu-type must not name a blank type").WithHint("pass type names such as gb10 or h100, repeated or comma-separated")
			}
		}
		if len(flags.gpuTypes) == 1 {
			body.Set("gpu_type", flags.gpuTypes[0])
		} else {
			body.Set("gpu_type", flags.gpuTypes)
		}
	}
	count, present := body["gpu"]
	switch {
	case cmd.Flags().Changed("gpu-count"):
		body.Set("gpu", flags.gpuCount)
	case !present:
		body.Set("gpu", int32(1))
	case count == nil:
		// The request's gpu is a required integer: null would decode as 0.
		return cerr.Usage(`invalid request body: "gpu" must be an integer, not null`).WithHint("omit it for 1 GPU, or pass --gpu-count")
	}
	return nil
}

func gpuCreateFlags(f *pflag.FlagSet, flags *sandboxCreateFlags) {
	f.StringSliceVar(&flags.gpuTypes, "gpu-type", nil, "GPU type, or several in order of preference (repeatable or comma-separated): gb10 (a whole NVIDIA DGX Spark), h100, or any other type name (default: the platform's default type)")
	f.Int32Var(&flags.gpuCount, "gpu-count", 1, "number of GPUs, each a whole card no other sandbox uses (gb10 takes 1)")
	flagPlaceholder(f, "gpu-type", "TYPE")
	// The placeholder hides the slice type from pflag, which would print an
	// empty list as "(default [])".
	f.Lookup("gpu-type").DefValue = ""
	flagPlaceholder(f, "gpu-count", "N")
}

func gpuCreateLifecycleFlags(f *pflag.FlagSet, flags *sandboxCreateFlags) {
	f.StringVar(&flags.onLifecycleTTL, "on-lifecycle-timeout", "", "action when --lifecycle-timeout elapses: delete (a GPU sandbox is never persistent)")
	f.StringVar(&flags.onIdleTimeout, "on-idle-timeout", "", "action when --idle-timeout elapses: delete (a GPU sandbox is never persistent)")
	flagPlaceholder(f, "on-lifecycle-timeout", "ACTION")
	flagPlaceholder(f, "on-idle-timeout", "ACTION")
}

// completeGpuTypes completes the last entry of a comma-separated --gpu-type
// list, keeping the entries before it.
func completeGpuTypes(_ *cobra.Command, _ []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	head, last := "", toComplete
	if i := strings.LastIndex(toComplete, ","); i >= 0 {
		head, last = toComplete[:i+1], toComplete[i+1:]
	}
	out := make([]cobra.Completion, 0, len(gpuTypes))
	for _, name := range prefixed(gpuTypes, last) {
		out = append(out, head+name)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}
