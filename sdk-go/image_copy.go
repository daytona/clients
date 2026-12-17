// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ImageCopy identifies a separate image in the destination project.
type ImageCopy struct {
	ID string
	// Status is pending, ready or failed.
	Status string
	Error  string
}

// CreateImageCopyOptions selects a named image and a destination in its organization.
type CreateImageCopyOptions struct {
	OrganizationID       string
	SourceProjectID      string
	DestinationProjectID string
	RegionID             string
	Name                 string
	// IdempotencyKey is a UUID. Reuse it when retrying the same operation.
	IdempotencyKey string
}

// GetImageCopyOptions selects a copy and optionally waits once for a status.
type GetImageCopyOptions struct {
	OrganizationID       string
	DestinationProjectID string
	RegionID             string
	// Wait is pending, ready or failed. Empty reads immediately.
	Wait string
	// Timeout bounds the server wait. Nil defaults to 30s, zero reads
	// immediately and the maximum is 60s. The context bounds the entire call.
	Timeout *time.Duration
}

// CreateCopy makes a one-time copy with an organization key granting copy:images.
// Files and environment values travel with the image. Standard storage charges
// apply. Changes and deletions in either project never affect the other image.
func (s *Images) CreateCopy(ctx context.Context, sourceImageID string, opts CreateImageCopyOptions) (*ImageCopy, error) {
	orgSegment, err := pathSegment(opts.OrganizationID)
	if err != nil {
		return nil, err
	}
	if err = idempotencyKeyText(opts.IdempotencyKey); err != nil {
		return nil, err
	}
	return s.copyRequest(ctx, apiRequest{
		Method:         http.MethodPost,
		Path:           "/orgs/" + orgSegment + "/image-copies",
		IdempotencyKey: opts.IdempotencyKey,
		Body: map[string]string{
			"source_image_id":        sourceImageID,
			"source_project_id":      opts.SourceProjectID,
			"destination_project_id": opts.DestinationProjectID,
			"region_id":              opts.RegionID,
			"name":                   opts.Name,
		},
	})
}

// GetCopy returns the latest status, including pending when a wait expires.
// To reuse a failed name, delete the failed destination image and use a new key.
func (s *Images) GetCopy(ctx context.Context, imageID string, opts GetImageCopyOptions) (*ImageCopy, error) {
	orgSegment, err := pathSegment(opts.OrganizationID)
	if err != nil {
		return nil, err
	}
	imageSegment, err := pathSegment(imageID)
	if err != nil {
		return nil, err
	}
	q := url.Values{"destination_project_id": {opts.DestinationProjectID}, "region_id": {opts.RegionID}}
	req := apiRequest{Method: http.MethodGet, Path: "/orgs/" + orgSegment + "/image-copies/" + imageSegment, Query: q}
	switch opts.Wait {
	case "":
	case "ready", "failed", "pending":
		q.Set("wait", opts.Wait)
		req.Timeout = 65 * time.Second
	default:
		return nil, badRequest("invalid image copy wait")
	}
	if opts.Timeout != nil {
		d := *opts.Timeout
		if d < 0 {
			return nil, badRequest("timeout must be non-negative")
		}
		q.Set("timeout_ms", strconv.FormatInt((min(d, time.Minute)+time.Millisecond-1).Milliseconds(), 10))
	}
	return s.copyRequest(ctx, req)
}

func (s *Images) copyRequest(ctx context.Context, req apiRequest) (*ImageCopy, error) {
	var raw JSONValue
	req.Result = &raw
	if err := s.client.api().do(ctx, req); err != nil {
		return nil, err
	}
	obj, err := parseObject(raw, "image copy")
	if err != nil {
		return nil, err
	}
	var copy ImageCopy
	if copy.ID, err = field[string](obj, "id", true); err != nil {
		return nil, err
	}
	if copy.Status, err = field[string](obj, "status", true); err != nil {
		return nil, err
	}
	if copy.Error, err = field[string](obj, "error", false); err != nil {
		return nil, err
	}
	return &copy, nil
}
