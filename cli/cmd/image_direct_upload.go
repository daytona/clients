// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/regions"
	"golang.org/x/sync/errgroup"
)

// Contexts above the multipart limit go straight to storage through
// POST /build-contexts, up to the platform's 1 GiB cap.
const imageContextDirectMaxBytes int64 = 1 << 30

const imageContextPartAttempts = 3

// Parts in flight at once. Each streams from the staged file, so memory stays
// a few buffers whatever the part size.
const imageContextPartConcurrency = 4

const imageContextCompleteAttempts = 3

// imageContextCompleteTimeout bounds one complete call: the API reads the
// whole stored archive back (up to 1 GiB) before it answers. Tests shorten it.
var imageContextCompleteTimeout = 10 * time.Minute

// imageContextPartBackoff is the pause before part attempt n+1; tests shorten it.
var imageContextPartBackoff = func(attempt int) time.Duration {
	return time.Duration(500<<attempt) * time.Millisecond
}

// imageContextCompleteBackoff is the pause before complete attempt n+1; tests shorten it.
var imageContextCompleteBackoff = func(attempt int) time.Duration {
	return time.Duration(1<<attempt) * time.Second
}

// imageContextPartIdle is how long a part attempt may go without moving a
// byte (connecting, sending the body, waiting for storage's answer) before it
// fails: the CLI's request timeout. A part has no total deadline, so a large
// part on a slow link is never cut while it moves. Tests shorten it.
var imageContextPartIdle = 60 * time.Second

// errImageContextPartStalled ends a part attempt that stopped moving.
var errImageContextPartStalled = errors.New("build context part made no progress")

// imageContextStorage uploads the parts. It is not the API client: the part
// URLs carry their own signature and must never receive the API credential,
// and its errors are never returned as they name the URL. It has no total
// timeout: each attempt is bounded by imageContextPartIdle instead.
var imageContextStorage = api.NoRedirects(nil)

// imageContextPartBody wraps a part's body before it is sent; tests slow it.
var imageContextPartBody = func(r io.Reader) io.Reader { return r }

// progressReader calls progress after every read that returned bytes.
type progressReader struct {
	r        io.Reader
	progress func()
}

func (p progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.progress()
	}
	return n, err
}

// stagedImageContext is the archive as a file that can be hashed and read by
// offset: a tar file as given, or a directory archived to a temporary file.
type stagedImageContext struct {
	file    *os.File
	size    int64
	sha256  string
	cleanup func()
}

// cancellableReader stops a long copy at the next read once ctx is done, so an
// interrupt does not wait for a whole archive to be hashed or written.
type cancellableReader struct {
	ctx context.Context
	r   io.Reader
}

func (c cancellableReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func stageImageContext(ctx context.Context, upload imageContextUpload) (*stagedImageContext, error) {
	if upload.file != "" {
		file, err := os.Open(upload.file)
		if err != nil {
			return nil, err
		}
		digest := sha256.New()
		size, err := io.Copy(digest, cancellableReader{ctx, file})
		if err != nil {
			_ = file.Close()
			return nil, err
		}
		return &stagedImageContext{file: file, size: size, sha256: hex.EncodeToString(digest.Sum(nil)), cleanup: func() { _ = file.Close() }}, nil
	}
	file, err := os.CreateTemp("", "daytona-context-*.tar")
	if err != nil {
		return nil, err
	}
	cleanup := func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}
	reader, err := upload.open()
	if err != nil {
		cleanup()
		return nil, err
	}
	digest := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, digest), cancellableReader{ctx, reader})
	_ = reader.Close()
	if err != nil {
		cleanup()
		return nil, err
	}
	return &stagedImageContext{file: file, size: size, sha256: hex.EncodeToString(digest.Sum(nil)), cleanup: cleanup}, nil
}

// postImageDirectContext stages the context and uploads it directly. Staging
// and the part uploads end with the raw context error when the caller's
// context ends; it is reported as the CLI's interrupt or timeout instead.
func postImageDirectContext(ctx context.Context, client *api.Client, meta imageBuildMeta, dockerfilePath string, upload imageContextUpload) (api.Raw[gen.AsyncOperation], error) {
	staged, err := stageImageContext(ctx, upload)
	if err == nil {
		defer staged.cleanup()
		var created api.Raw[gen.AsyncOperation]
		if created, err = postImageDirect(ctx, client, meta, dockerfilePath, staged); err == nil {
			return created, nil
		}
	}
	if callerErr := cerr.FromContext(ctx); callerErr != nil {
		return api.Raw[gen.AsyncOperation]{}, callerErr
	}
	return api.Raw[gen.AsyncOperation]{}, err
}

// postImageDirect uploads the context to storage, then builds from the
// verified upload.
func postImageDirect(ctx context.Context, client *api.Client, meta imageBuildMeta, dockerfilePath string, staged *stagedImageContext) (api.Raw[gen.AsyncOperation], error) {
	var created api.Raw[gen.AsyncOperation]
	if staged.size > imageContextDirectMaxBytes {
		return created, cerr.Usage("build context exceeds the 1 GiB limit (%d bytes)", staged.size)
	}
	declare := gen.CreateBuildContextUploadRequest{Dockerfile: &dockerfilePath, Bytes: staged.size, Sha256: staged.sha256, BuilderSandbox: regions.BuilderSandbox(meta.region)}
	var upload gen.BuildContextUpload
	if err := client.Do(ctx, http.MethodPost, "/build-contexts", nil, declare, &upload); err != nil {
		return created, err
	}
	if upload.State != gen.BuildContextUploadStateReady {
		if err := putImageContextParts(ctx, staged, upload.Parts, client.ConfiguredURL); err != nil {
			return created, err
		}
		if err := completeImageContextUpload(ctx, client, upload); err != nil {
			return created, err
		}
	}
	// The build must name the region the upload was verified in.
	build := gen.CreateImageRequest{ContextUploadId: &upload.Id, BuilderSandbox: regions.BuilderSandbox(upload.RegionId)}
	if name := meta.fields["name"]; name != "" {
		build.Name = &name
	}
	if arch := meta.fields["cpu_arch"]; arch != "" {
		build.CpuArch = &arch
	}
	if raw := meta.fields["create_timeout_seconds"]; raw != "" {
		seconds, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return created, cerr.Usage("invalid create timeout %q", raw)
		}
		build.CreateTimeoutSeconds = &seconds
	}
	err := client.DoWithHeaders(ctx, http.MethodPost, "/images", nil, regions.DeprecatedHeader(meta.deprecated), build, &created)
	return created, err
}

// putImageContextParts uploads every part, a bounded number at a time. The
// first failure cancels the parts still in flight and is the one returned.
// No part is sent unless every part URL uses https, or plain http for a
// loopback host or when configuredAPIURL uses http (api.ServedURLAllowed).
func putImageContextParts(ctx context.Context, staged *stagedImageContext, parts []gen.BuildContextUploadPart, configuredAPIURL string) error {
	var total int64
	ordered := true
	for i, part := range parts {
		if int(part.PartNumber) != i+1 || part.Bytes <= 0 {
			ordered = false
		}
		total += part.Bytes
	}
	if !ordered || total != staged.size {
		return cerr.New(cerr.ExitFailure, "build context upload parts do not cover the archive")
	}
	for _, part := range parts {
		if !api.ServedURLAllowed(part.Url, configuredAPIURL) {
			return api.ServedURLError("build context upload URL")
		}
	}
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(imageContextPartConcurrency)
	var offset int64
	for _, part := range parts {
		start := offset
		offset += part.Bytes
		group.Go(func() error { return putImageContextPart(groupCtx, staged.file, start, part) })
	}
	return group.Wait()
}

// completeImageContextUpload asks the API to verify the uploaded archive. The
// API answers a repeated complete of a verified upload with that upload, so a
// call that timed out or met a server or network failure is sent again.
func completeImageContextUpload(ctx context.Context, client *api.Client, upload gen.BuildContextUpload) error {
	long := client.WithTimeoutAtLeast(imageContextCompleteTimeout)
	complete := gen.CompleteBuildContextUploadRequest{RegionId: upload.RegionId}
	path := "/build-contexts/" + upload.Id.String() + "/complete"
	for attempt := 0; ; attempt++ {
		var completed gen.BuildContextUpload
		err := long.Do(ctx, http.MethodPost, path, nil, complete, &completed)
		if err == nil || ctx.Err() != nil || attempt+1 >= imageContextCompleteAttempts || !retryableComplete(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(imageContextCompleteBackoff(attempt)):
		}
	}
}

func retryableComplete(err error) bool {
	var apiErr *api.APIError
	if errors.As(err, &apiErr) {
		return apiErr.Status >= 500 && apiErr.Status != http.StatusNotImplemented
	}
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}

// putImageContextPartAttempt sends one attempt of a part. It fails with
// errImageContextPartStalled as its context's cause once no bytes move for
// imageContextPartIdle.
func putImageContextPartAttempt(ctx context.Context, file *os.File, offset int64, part gen.BuildContextUploadPart) (int, bool, error) {
	attemptCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	idle := time.AfterFunc(imageContextPartIdle, func() { cancel(errImageContextPartStalled) })
	defer idle.Stop()
	body := progressReader{r: imageContextPartBody(io.NewSectionReader(file, offset, part.Bytes)), progress: func() { idle.Reset(imageContextPartIdle) }}
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodPut, part.Url, body)
	if err != nil {
		return 0, false, err
	}
	req.ContentLength = part.Bytes
	resp, err := imageContextStorage.Do(req)
	if err != nil {
		return 0, errors.Is(context.Cause(attemptCtx), errImageContextPartStalled), err
	}
	if !api.IsRedirect(resp.StatusCode) {
		_, _ = io.Copy(io.Discard, resp.Body)
	}
	_ = resp.Body.Close()
	return resp.StatusCode, false, nil
}

func putImageContextPart(ctx context.Context, file *os.File, offset int64, part gen.BuildContextUploadPart) error {
	if _, err := http.NewRequest(http.MethodPut, part.Url, nil); err != nil {
		return cerr.New(cerr.ExitFailure, "build context part %d has an unusable upload URL", part.PartNumber)
	}
	status := 0
	stalled := false
	for attempt := 0; attempt < imageContextPartAttempts; attempt++ {
		var err error
		status, stalled, err = putImageContextPartAttempt(ctx, file, offset, part)
		if err != nil {
			// Only the caller's context ends the upload; a stalled attempt is
			// retried.
			if ctx.Err() != nil {
				return ctx.Err()
			}
			status = 0
		} else {
			if status >= 200 && status < 300 {
				return nil
			}
			if api.IsRedirect(status) {
				return cerr.New(cerr.ExitFailure,
					"storage answered build context part %d with HTTP %d: unexpected redirect (the CLI does not follow redirects)", part.PartNumber, status)
			}
			// Not CodeForStatus: a storage 403 is an expired or refused part
			// URL, not a missing API permission.
			if status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests {
				return cerr.New(cerr.ExitFailure,
					"storage refused build context part %d (HTTP %d); its upload URL may have expired, run the build again", part.PartNumber, status)
			}
		}
		if attempt+1 < imageContextPartAttempts {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(imageContextPartBackoff(attempt)):
			}
		}
	}
	if stalled {
		return cerr.New(cerr.ExitTimeout, "build context part %d made no progress for %s", part.PartNumber, imageContextPartIdle)
	}
	if status == 0 {
		return cerr.New(cerr.ExitFailure, "build context part %d could not reach storage", part.PartNumber)
	}
	return cerr.New(cerr.ExitFailure, "storage did not accept build context part %d (HTTP %d)", part.PartNumber, status)
}
