// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
)

func workContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, deadline.Add(-5*time.Second))
	}
	return context.WithTimeout(ctx, 40*time.Second)
}

func (r *Runtime) importImage(ctx context.Context, c *api.Client, in createInput) (gen.Image, error) {
	source := &gen.PublicImageSource{}
	if err := source.FromPublicImageSource0(gen.PublicImageSource0{Type: "registry", Ref: *in.Image}); err != nil {
		return gen.Image{}, err
	}
	request := gen.CreateImageRequest{Source: source}
	if strings.TrimSpace(value(in.Region)) != "" {
		request.BuilderSandbox = &gen.BuilderSandbox{RegionId: in.Region}
	}
	// The API counts the use of deprecated inputs; this tool has none.
	headers := http.Header{"X-Daytona-Deprecated": {"none"}}
	var operation gen.AsyncOperation
	if err := c.DoWithHeaders(ctx, http.MethodPost, "/images", nil, headers, request, &operation); err != nil {
		return gen.Image{}, err
	}
	if operation.Id == "" {
		return gen.Image{}, invalid("image import response omitted id")
	}
	waitCtx, cancel := workContext(ctx)
	defer cancel()
	regional, err := r.regionClient(ctx, value(in.Region))
	if err != nil {
		return gen.Image{}, err
	}
	status := operation.Status
	for {
		var image gen.Image
		query := url.Values{"wait": {"ready"}, "timeout_ms": {waitMillis(waitCtx)}}
		if err := regional.Do(waitCtx, http.MethodGet, "/images/"+url.PathEscape(operation.Id), query, nil, &image); err != nil {
			if waitCtx.Err() != nil {
				return gen.Image{}, &ToolError{Code: "IMAGE_IMPORTING", Message: fmt.Sprintf("image %s is %s and is still being imported; call sandbox_create again with the same arguments", operation.Id, status)}
			}
			return gen.Image{}, err
		}
		status = image.Status
		switch image.Status {
		case "ready":
			if image.Id == "" {
				return gen.Image{}, invalid("ready image response omitted id")
			}
			return image, nil
		case "failed":
			return gen.Image{}, &ToolError{Code: "IMAGE_IMPORT_FAILED", Message: fmt.Sprintf("image %s failed: %s", operation.Id, value(image.Error))}
		}
		if err := waitPoll(waitCtx); err != nil {
			return gen.Image{}, &ToolError{Code: "IMAGE_IMPORTING", Message: fmt.Sprintf("image %s is %s and is still being imported; call sandbox_create again with the same arguments", operation.Id, status)}
		}
	}
}

func (r *Runtime) waitCreated(ctx context.Context, c *api.Client, created gen.SandboxCreateOperation) (gen.Sandbox, error) {
	detail := gen.Sandbox{Id: created.Id, Name: created.Name, Status: created.Status,
		Image: created.Image, LifecyclePolicy: created.LifecyclePolicy, Class: "linux"}
	waitCtx, cancel := workContext(ctx)
	defer cancel()
	resolved, err := r.Resolve(waitCtx, created.Id)
	if err != nil {
		return detail, err
	}
	c, detail = resolved.Client, resolved.Detail
	for detail.Status != "running" {
		switch detail.Status {
		case "failed", "lost", "deleted", "deleting":
			return detail, &ToolError{Code: "SANDBOX_TERMINAL", Message: fmt.Sprintf("sandbox %s is %s: %s", detail.Id, detail.Status, value(detail.Error))}
		}
		if err := waitPoll(waitCtx); err != nil {
			return detail, nil
		}
		if err := c.Do(waitCtx, http.MethodGet, sandboxPath(detail.Id), url.Values{"wait": {"running"}, "timeout_ms": {waitMillis(waitCtx)}}, nil, &detail); err != nil {
			if waitCtx.Err() != nil {
				return detail, nil
			}
			return detail, err
		}
	}
	return detail, nil
}

func waitMillis(ctx context.Context) string {
	deadline, ok := ctx.Deadline()
	if !ok {
		return "30000"
	}
	return strconv.FormatInt(max(1, min(30000, time.Until(deadline).Milliseconds())), 10)
}

// pollInterval paces the reads of a wait that the server does not hold.
const pollInterval = 200 * time.Millisecond

func waitPoll(ctx context.Context) error { return waitPollFor(ctx, pollInterval) }

func waitPollFor(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func value[T any](v *T) T {
	if v != nil {
		return *v
	}
	var zero T
	return zero
}
