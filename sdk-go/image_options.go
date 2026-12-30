// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"strings"
	"time"
	"unicode/utf8"

	wire "go.daytona.com/sdk/v2/internal/gen/api"
)

// CPUArch is the CPU architecture of a sandbox or image.
type CPUArch string

const (
	// CPUArchAMD64 selects x86-64.
	CPUArchAMD64 CPUArch = "amd64"
	// CPUArchARM64 selects ARM64.
	CPUArchARM64 CPUArch = "arm64"
)

// BuilderSandbox describes the builder that makes an image, for example
// BuildImageOptions{BuilderSandbox: BuilderSandbox{Region: "<region>"}}.
type BuilderSandbox struct {
	// Region is the region the build or import runs in: an ID that
	// "daytona region list" shows, but not a group of regions such as "earth".
	// Empty, blank or "local" uses the default. To choose where a sandbox runs,
	// set the region when you create it. An empty value counts as unset beside a
	// deprecated BuildImageOptions.Region, which then selects the region; a blank
	// one or "local" beside another region returns ErrBadRequest.
	Region string
}

// BuildImageOptions controls image naming, retention and placement.
type BuildImageOptions struct {
	// Name makes an image permanent; empty creates an anonymous image.
	Name string
	// IdleExpiry is the anonymous image's idle retention. Zero omits it,
	// WaitForever requests the server maximum; otherwise use positive whole seconds.
	// Named images cannot combine Name and IdleExpiry.
	IdleExpiry time.Duration
	// Region is the region the build or import runs in, under the option's older
	// name. If BuilderSandbox.Region is set too, a different region returns
	// ErrBadRequest before any request.
	//
	// Deprecated: use BuilderSandbox: BuilderSandbox{Region: "<region>"}.
	Region string
	// BuilderSandbox describes the builder that makes the image. Its Region
	// chooses where the build or import runs.
	BuilderSandbox BuilderSandbox
	// CPUArch selects amd64 or arm64; empty uses the server default.
	CPUArch CPUArch
	// CreateTimeout is how long a Dockerfile build may wait for a builder
	// before the server fails the image with the error queue_timed_out (a wait
	// then returns *ImageBuildTimeoutError with Reason "queue_timed_out"). Nil
	// omits it and keeps the server default; WaitForever selects the server
	// maximum; otherwise whole seconds (0 returns ErrBadRequest before a request).
	// A short one is the fail-fast choice for callers that fail over to
	// another region.
	CreateTimeout *time.Duration
}

// BuildFromContextOptions selects a Dockerfile in a path or reader build context.
type BuildFromContextOptions struct {
	// BuildImageOptions controls naming, retention and placement.
	BuildImageOptions
	// Dockerfile is the relative path inside the context; empty uses Dockerfile.
	Dockerfile string
	// Timeout bounds only the build submission after upload. Zero uses the
	// client's request timeout; NoTimeout disables it. Uploads have their own
	// no-progress bound from the client's request timeout, not this total bound.
	Timeout time.Duration
}

// PullImageOptions controls a registry import.
type PullImageOptions struct {
	// BuildImageOptions controls naming, retention and placement.
	BuildImageOptions
	// Wait defaults to true when nil; false returns after submission and lookup.
	Wait *bool
	// Timeout bounds submission, lookup and readiness together. Zero or
	// WaitForever is unbounded; caller cancellation always applies.
	Timeout time.Duration
}

// BuildImageWaitOptions controls a build followed by readiness.
type BuildImageWaitOptions struct {
	// BuildImageOptions controls naming, retention and placement.
	BuildImageOptions
	// Timeout starts after submission and its initial lookup, excluding local
	// archiving and upload. Zero or WaitForever has no SDK readiness deadline.
	Timeout time.Duration
}

type imageRegistrySource struct {
	Type string `json:"type"`
	Ref  string `json:"ref"`
}

type imageBuildRequest struct {
	Name            string               `json:"name,omitempty"`
	IdleExpiry      *int64               `json:"idle_expiry_seconds,omitempty"`
	BuilderSandbox  *wire.BuilderSandbox `json:"builder_sandbox,omitempty"`
	CPUArch         CPUArch              `json:"cpu_arch,omitempty"`
	Source          *imageRegistrySource `json:"source,omitempty"`
	Dockerfile      string               `json:"dockerfile,omitempty"`
	ContextUploadID string               `json:"context_upload_id,omitempty"`
	CreateTimeout   *int64               `json:"create_timeout_seconds,omitempty"`
	// Region is sent as BuilderSandbox, which submit sets from it.
	Region string `json:"-"`
	// Deprecated says whether the caller used the deprecated Region; it is sent
	// as the X-Daytona-Deprecated header only, so the API can count its use.
	Deprecated string `json:"-"`
}

func imageOptions(options BuildImageOptions) (imageBuildRequest, error) {
	result := imageBuildRequest{Name: options.Name, CPUArch: options.CPUArch, Deprecated: "none"}
	if options.Region != "" {
		result.Deprecated = "image-region"
	}
	if options.Name != "" && (createTrim(options.Name) == "" || !utf8.ValidString(options.Name)) {
		return result, badRequest("Name must be a non-empty UTF-8 string")
	}
	var err error
	if result.Region, err = builderRegion(options); err != nil {
		return result, err
	}
	switch options.CPUArch {
	case "", CPUArchAMD64, CPUArchARM64:
	default:
		return result, badRequest("CPUArch must be amd64 or arm64")
	}
	switch {
	case options.IdleExpiry == 0:
	case options.IdleExpiry == WaitForever:
		maximum := int64(-1)
		result.IdleExpiry = &maximum
	case options.IdleExpiry < 0 || options.IdleExpiry%time.Second != 0:
		return result, badRequest("IdleExpiry must be positive whole seconds or WaitForever")
	default:
		seconds := wireSeconds(options.IdleExpiry)
		result.IdleExpiry = &seconds
	}
	if result.CreateTimeout, err = imageCreateTimeout(options.CreateTimeout); err != nil {
		return result, err
	}
	if result.Name != "" && result.IdleExpiry != nil {
		return result, badRequest("IdleExpiry applies only to anonymous images; omit Name or IdleExpiry")
	}
	return result, nil
}

// builderRegion is the region an image is built or imported in, from
// BuilderSandbox or the deprecated Region; empty is the default region.
func builderRegion(options BuildImageOptions) (string, error) {
	selected, err := selectImageRegion(options.BuilderSandbox.Region, "BuilderSandbox.Region")
	if err != nil || options.Region == "" {
		return selected, err
	}
	deprecated, err := selectImageRegion(options.Region, "Region")
	if err != nil {
		return "", err
	}
	if options.BuilderSandbox.Region != "" && selected != deprecated {
		return "", badRequest("Region and BuilderSandbox.Region name different regions; set only BuilderSandbox")
	}
	return deprecated, nil
}

// builderSandbox is the wire form of a builder's region; nil for the default one.
func builderSandbox(region string) *wire.BuilderSandbox {
	if region == "" {
		return nil
	}
	return &wire.BuilderSandbox{RegionId: &region}
}

func selectImageRegion(region, name string) (string, error) {
	trimmed := createTrim(region)
	if trimmed == "" || strings.EqualFold(trimmed, "local") {
		return "", nil
	}
	return region, headerText(region, name)
}

// imageCreateTimeout is the wire CreateTimeout of a build. Zero is refused
// here, as CreateFromBuild refuses it, rather than sent for the server to
// refuse.
func imageCreateTimeout(input *time.Duration) (*int64, error) {
	seconds, err := queueBudget("CreateTimeout", input)
	if err == nil && seconds != nil && *seconds == 0 {
		err = badRequest("CreateTimeout must not be 0")
	}
	return seconds, err
}
