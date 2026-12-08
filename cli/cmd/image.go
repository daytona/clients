// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"net/http"
	"net/url"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/spf13/cobra"
)

func init() {
	Register(newImageCommand)
}

func newImageCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:     "image",
		Short:   "Manage images",
		Long:    "Manage images.\nExamples:\n  daytona image create my-base --ref python:3.12\n  daytona image list --all",
		GroupID: GroupWorkload,
	}
	cmd.AddCommand(
		newImageImportCommand(),
		newImageBuildCommand(),
		newImageCaptureCommand(),
		newImagePromoteCommand(),
		newImageListCommand(),
		newImageGetCommand(),
		newImageDeleteCommand(),
		newImageLogsCommand(),
		newImageBuildsCommand(),
	)
	return cmd
}

func newImageGetCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "get <id-or-name>",
		Short: "Get one image",
		Long:  "Get one image by its img_… id or its name. The name search is reserved for the search route: read an image named search by its id.\nExamples:\n  daytona image get img_123\n  daytona image get py312",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			// A usage error, so before any credential or profile work.
			if err := refuseSearchName("image", args[0]); err != nil {
				return err
			}
			a := FromContext(cmd.Context())
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			var image api.Raw[gen.Image]
			if err := client.Do(cmd.Context(), http.MethodGet, "/images/"+url.PathEscape(args[0]), nil, nil, &image); err != nil {
				return err
			}
			return a.Printer().Object(image, imageKV(image.V))
		},
	}
}

func newImageDeleteCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "delete <id-or-name>",
		Short: "Delete an image",
		Long:  "Delete an image by id or name; the acknowledgement repeats the reference as given.\nA 409 SANDBOX_TRANSITION_IN_PROGRESS (the only sandboxes still using it are being deleted) is retried for up to 30 seconds; a plain 409 CONFLICT fails at once.\nExample:\n  daytona image delete <id-or-name> --yes",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			if err := a.Confirm("delete", args[0]); err != nil {
				return err
			}
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			if err := retrySandboxTransition(cmd.Context(), func() error {
				return client.Do(cmd.Context(), http.MethodDelete, "/images/"+url.PathEscape(args[0]), nil, nil, nil)
			}); err != nil {
				return err
			}
			return printAck(a, "ref", args[0], "deleted", "")
		},
	}
}

// imageNameRulesHelp is the name rule every command that names an image shows.
const imageNameRulesHelp = "A name may not start with a resource id prefix (img_, snap_, sbx_, vol_, fn_): 400 IMAGE_NAME_RESERVED.\n"

// imageIdleExpiryHelp describes --idle-expiry on the commands that create an
// anonymous image.
const imageIdleExpiryHelp = "idle retention of an anonymous image (Go duration in whole seconds, or max): it is deleted once that long passes without a sandbox created from it; omitted or max uses the longest the platform allows (7 days by default). Not with a name: a named image is permanent"

// newIdleExpiryFlag returns the --idle-expiry value; max sends -1, the API's
// "longest allowed".
func newIdleExpiryFlag() *secondsFlag {
	return &secondsFlag{keywords: map[string]int64{"max": -1}}
}

// setImageIdleExpiry puts --idle-expiry into body, refusing it beside a name
// (the API answers 400 for a named image, which is permanent).
func setImageIdleExpiry(cmd *cobra.Command, body map[string]any, idle *secondsFlag) error {
	if !cmd.Flags().Changed("idle-expiry") {
		return nil
	}
	if name, ok := body["name"]; ok && name != nil {
		return cerr.Usage("--idle-expiry applies only to an anonymous image; a named image is permanent").
			WithHint("drop the name to create an anonymous image, or drop --idle-expiry")
	}
	body["idle_expiry_seconds"] = idle.seconds
	return nil
}

func newImageCaptureCommand() *cobra.Command {
	var name string
	idle := newIdleExpiryFlag()
	cmd := &cobra.Command{
		Use:   "capture <sandbox>",
		Short: "Capture a sandbox filesystem as an image",
		Long: "Capture only a sandbox disk as an image. For memory capture, use `daytona snapshot create`.\n" +
			"A macOS sandbox must be persistent and stopped; the capture answers DISK_NOT_READY while its disk is not ready yet (retry later).\n" +
			"A Linux or Windows sandbox still starting, or a macOS sandbox still stopping, is retried for up to 30 seconds before capture is accepted.\n" +
			"Requires write:images and write:sandboxes.\n" +
			imageNameRulesHelp + "A --name that already exists answers 409 IMAGE_NAME_TAKEN.\n" +
			"Example:\n  daytona image capture <sandbox> --name saved-image",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			body := map[string]any{}
			if cmd.Flags().Changed("name") {
				body["name"] = name
			}
			if err := setImageIdleExpiry(cmd, body, idle); err != nil {
				return err
			}
			req, err := workload.DecodeBody[gen.CreateSandboxImageRequest](body)
			if err != nil {
				return err
			}
			home, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			resolved, err := workload.ResolveSandbox(cmd.Context(), home, workload.NewCatalogCache(), args[0])
			if err != nil {
				return err
			}
			var created api.Raw[gen.AsyncOperation]
			if err := retrySandboxTransition(cmd.Context(), func() error {
				return resolved.Client.Do(cmd.Context(), http.MethodPost, "/sandboxes/"+url.PathEscape(resolved.Detail.Id)+"/images", nil, req, &created)
			}); err != nil {
				return err
			}
			if a.Globals.NoWait {
				return a.Printer().Object(created, [][2]string{{"id", created.V.Id}, {"status", created.V.Status}})
			}
			timeout, err := workload.ParseTimeout(a.Globals.Timeout)
			if err != nil {
				return err
			}
			final, err := workload.WaitForImage(cmd.Context(), resolved.Client, created.V.Id, timeout)
			if err != nil {
				return err
			}
			return a.Printer().Object(final, imageKV(final.V))
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "image name (omitted: an anonymous image, kept for --idle-expiry)")
	addSecondsFlag(cmd.Flags(), idle, "idle-expiry", "", imageIdleExpiryHelp)
	addWaitFlags(cmd)
	return cmd
}

func newImagePromoteCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "promote <image> <name>",
		Short: "Name an anonymous image, making it permanent",
		Long: "Name an anonymous image, making it permanent (PATCH /images/{id}).\n" +
			"Promotion only: an image that already has a name answers 409 — renaming a named image is not offered.\n" +
			imageNameRulesHelp + "A name that already exists answers 409 IMAGE_NAME_TAKEN.\n" +
			"Example:\n  daytona image promote img_abc123 saved-image",
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			var image api.Raw[gen.Image]
			if err := client.Do(cmd.Context(), http.MethodPatch, "/images/"+url.PathEscape(args[0]), nil, gen.UpdateImageRequest{Name: args[1]}, &image); err != nil {
				return err
			}
			return a.Printer().Object(image, imageKV(image.V))
		},
	}
	return cmd
}

func printCreatedImage(ctx context.Context, a *app.App, client *api.Client, raw api.Raw[gen.AsyncOperation]) error {
	created := raw.V
	if a.Globals.NoWait {
		return a.Printer().Object(raw, [][2]string{{"id", created.Id}, {"status", created.Status}})
	}
	timeout, err := workload.ParseTimeout(a.Globals.Timeout)
	if err != nil {
		return err
	}
	image, err := workload.WaitForImage(ctx, client, created.Id, timeout)
	if err != nil {
		return err
	}
	return a.Printer().Object(image, imageKV(image.V))
}
