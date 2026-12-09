// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"net/url"
	"strconv"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/output"
	"github.com/spf13/cobra"
)

func newImageBuildsCommand() *cobra.Command {
	var flags pageFlags
	cmd := &cobra.Command{
		Use:   "builds <id-or-name>",
		Short: "List an image's builds",
		Long: "List an image's builds by its img_… id or its name, newest first (GET /images/{id}/builds).\n" +
			"Each build is one run of the image's Dockerfile on a dedicated builder; an image that was not built from a Dockerfile has no builds.\n" +
			"CAUSE says who caused a failed build: build_command, build_deadline or image_too_large (the Dockerfile or the image), or platform (not charged); CHARGE is where the build's charge stands.\n" +
			"Examples:\n  daytona image builds my-app\n  daytona image builds img_123 --all -o json",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkImageRef(args[0]); err != nil {
				return err
			}
			a := FromContext(cmd.Context())
			client, _, err := a.WorkloadClient(cmd.Context(), pickProject(a))
			if err != nil {
				return err
			}
			path := "/images/" + url.PathEscape(args[0]) + "/builds"
			fetch := func(ctx context.Context, cursor string) (output.List[api.Raw[gen.ImageBuild]], error) {
				return getRawList[gen.ImageBuild](ctx, client, path, listQuery(flags, cursor), "image_builds")
			}
			var list output.List[api.Raw[gen.ImageBuild]]
			if flags.all {
				list, err = collectPaged(cmd.Context(), flags.cursor, fetch)
			} else {
				list, err = fetch(cmd.Context(), flags.cursor)
			}
			if err != nil {
				return err
			}
			return listOutRaw(a.Printer(), list, imageBuildTable)
		},
	}
	addPageFlags(cmd, &flags)
	return cmd
}

// checkImageRef refuses `.` and `..` as an image reference: they name no
// image, and would be resolved away as path segments before the request
// reaches the API. A blank one is refused for every command
// (refuseBlankArgs).
func checkImageRef(ref string) error {
	if ref == "." || ref == ".." {
		return cerr.Usage("the image id or name must not be . or ..")
	}
	return nil
}

func imageBuildTable(items []gen.ImageBuild) output.Table {
	rows := make([][]string, 0, len(items))
	for _, item := range items {
		rows = append(rows, []string{
			item.Id.String(), string(item.Status), formatPtr(item.Cause), item.StartedAt.Format(time.RFC3339),
			(time.Duration(item.DurationSeconds) * time.Second).String(),
			strconv.FormatFloat(item.Cpu, 'f', -1, 64), strconv.FormatInt(int64(item.MemoryMib), 10),
			item.RegionId, formatBoolPtr(item.Billable), string(item.ChargeStatus), formatPtr(item.Error),
		})
	}
	return output.Table{Headers: []string{"ID", "STATUS", "CAUSE", "STARTED", "DURATION", "CPU", "MEMORY_MIB", "REGION", "BILLABLE", "CHARGE", "ERROR"}, Rows: rows}
}

// imageBuildSummary is an image's newest build in one cell: its status, and
// for a failed build who caused it.
func imageBuildSummary(build *gen.ImageBuild) string {
	if build == nil {
		return ""
	}
	if build.Cause != nil {
		return string(build.Status) + " (" + string(*build.Cause) + ")"
	}
	return string(build.Status)
}

func formatBoolPtr(value *bool) string {
	if value == nil {
		return ""
	}
	return strconv.FormatBool(*value)
}
