// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
)

func newOrgImageCopyCmd() *cobra.Command {
	var src, dst, name, key string
	var wait bool
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "copy-image <image>",
		Short: "Make a one-time image copy in another project",
		Long: "Make a one-time image copy in another project of the same organization. " +
			"Changes and deletions in either project never affect the other image. Files and environment values travel with the image. Standard image storage charges apply. " +
			"Use --org and an organization API key with copy:images, or sign in. Pass the source home region with --region. " +
			"Retry an uncertain request with the same UUID. A wait timeout leaves the copy running.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			a := FromContext(cmd.Context())
			if src == "" || dst == "" || name == "" || a.Globals.Region == "" || key == "" {
				return cerr.Usage("--source-project, --destination-project, --name, --region and --idempotency-key are required")
			}
			if err := uuid.Validate(key); err != nil {
				return cerr.Usage("--idempotency-key must be a UUID")
			}
			if timeout <= 0 {
				return cerr.Usage("--timeout must be positive")
			}
			org, client, err := orgRegionScope(cmd)
			if err != nil {
				return err
			}
			path := "/orgs/" + url.PathEscape(org) + "/image-copies"
			source, err := uuid.Parse(src)
			if err != nil {
				return cerr.Usage("--source-project must be a project UUID")
			}
			destination, err := uuid.Parse(dst)
			if err != nil {
				return cerr.Usage("--destination-project must be a project UUID")
			}
			body := gen.CreateImageCopyRequest{SourceImageId: args[0], SourceProjectId: source, DestinationProjectId: destination, RegionId: a.Globals.Region, Name: name}
			var accepted gen.AsyncOperation
			if err = client.DoWithHeaders(cmd.Context(), http.MethodPost, path, nil, http.Header{"Idempotency-Key": {key}}, body, &accepted); err != nil {
				return err
			}
			if accepted.Id == "" || accepted.Status == "" {
				return cerr.New(cerr.ExitFailure, "incomplete image copy response")
			}
			if wait && accepted.Status == "pending" {
				if err = waitImageCopy(cmd.Context(), client, path, dst, a.Globals.Region, &accepted, timeout); err != nil {
					return err
				}
			}
			if accepted.Status == "failed" {
				return cerr.New(cerr.ExitFailure, "image copy %s failed. To reuse the name, delete the failed destination image and submit a new key", accepted.Id)
			}
			return a.Printer().Object(accepted, [][2]string{{"ID", accepted.Id}, {"Status", accepted.Status}})
		},
	}
	addRegionFlag(cmd, "home region ID of the source image")
	f := cmd.Flags()
	f.StringVar(&src, "source-project", "", "source project ID")
	f.StringVar(&dst, "destination-project", "", "destination project ID")
	f.StringVar(&name, "name", "", "destination image name")
	f.StringVar(&key, "idempotency-key", "", "UUID for this copy and its retries")
	f.BoolVar(&wait, "wait", false, "wait until the copy is ready or fails")
	f.DurationVar(&timeout, "timeout", 30*time.Minute, "total wait budget")
	withOrgRegionHints(cmd)
	return cmd
}

func waitImageCopy(parent context.Context, client *mgmtClient, path, dst, region string, result *gen.AsyncOperation, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	q := url.Values{"destination_project_id": {dst}, "region_id": {region}, "wait": {"ready"}}
	for result.Status == "pending" {
		q.Set("timeout_ms", strconv.FormatInt(max(0, min(time.Until(deadline), 30*time.Second).Milliseconds()), 10))
		var status gen.ImageCopy
		err := client.Do(ctx, http.MethodGet, path+"/"+url.PathEscape(result.Id), q, nil, &status)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return cerr.New(cerr.ExitTimeout, "timed out waiting for image copy %s. It continues in the destination project", result.Id)
		}
		if err != nil {
			return err
		}
		if status.Id != result.Id || (status.Status != "pending" && status.Status != "ready" && status.Status != "failed") {
			return cerr.New(cerr.ExitFailure, "unexpected image copy response for %s", result.Id)
		}
		result.Status = status.Status
		if result.Status == "pending" {
			select {
			case <-ctx.Done():
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					return cerr.New(cerr.ExitTimeout, "timed out waiting for image copy %s. It continues in the destination project", result.Id)
				}
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	return nil
}
