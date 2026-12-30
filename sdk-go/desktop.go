// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"math"
	"unicode/utf8"
)

// DesktopEnvironment is a Linux desktop session.
type DesktopEnvironment string

const (
	// DesktopEnvironmentXFCE is the XFCE desktop, the default.
	DesktopEnvironmentXFCE DesktopEnvironment = "xfce"
	// DesktopEnvironmentGNOME is the GNOME desktop.
	DesktopEnvironmentGNOME DesktopEnvironment = "gnome"
	// DesktopEnvironmentUnknown is an environment this SDK does not know; see
	// DesktopSettings.RawEnvironment.
	DesktopEnvironmentUnknown DesktopEnvironment = "unknown"
)

// DesktopResolution is a desktop size in pixels. Supported sizes depend on
// the sandbox class (DesktopConfig or MacOSDesktopConfig).
type DesktopResolution struct {
	// Width is the width in pixels.
	Width int
	// Height is the height in pixels.
	Height int
}

// DesktopConfig provisions a desktop on a Linux sandbox created from an image
// (Create, CreateFromBuild). A zero DesktopConfig asks for the server's
// default, XFCE at 1280x720.
//
// Desktop creates are available only where the deployment enables them;
// elsewhere the create returns ErrFeatureNotEnabled (403 FEATURE_NOT_ENABLED,
// Error.Details.Feature "desktop"). The server returns ErrBadRequest for an
// unsupported environment or resolution, and for limits below the desktop's
// floor: Resources.CPUMax / MemoryMaxMiB (or their defaults) of at least
// 1 core and 2048 MiB for XFCE, 2 cores and 8192 MiB for GNOME. Snapshot and
// fork creates take no desktop. For macOS use MacOSDesktopConfig.
//
// These are create-time settings. Computer use has its own types for the
// running desktop: ComputerUseResolution and ComputerUseDesktopEnvironment,
// which ComputerUse.Start / Restart take and its status reports. They describe
// the same sizes and environments; convert with DesktopResolution(r) and
// DesktopEnvironment(e).
type DesktopConfig struct {
	// Environment is DesktopEnvironmentXFCE or DesktopEnvironmentGNOME; empty
	// (the zero value) uses the server's default (XFCE), and a whitespace-only
	// value returns ErrBadRequest before any request. The Python and
	// TypeScript SDKs refuse an empty environment, since their omitted member
	// is the default.
	Environment DesktopEnvironment
	// Resolution is the desktop size; nil uses the server's default (1280x720).
	// Each axis must be within 0..math.MaxInt32, or the create returns
	// ErrBadRequest before any request.
	Resolution *DesktopResolution
}

// MacOSDesktopConfig selects the macOS desktop size at creation.
type MacOSDesktopConfig struct {
	// Resolution is 1280x800 (the default when nil), 1600x900 or 1920x1080.
	Resolution *DesktopResolution
}

// DesktopSettings are the desktop settings a sandbox was created with: for a
// sandbox created with a desktop, the request with the server's defaults
// filled in; for one restored from a snapshot or forked, the settings captured
// from its source. They are not live state: a desktop restart can change the
// settings the sandbox runs with, and ComputerUse().Displays().Info reports
// the live display size.
type DesktopSettings struct {
	// Environment is the normalized environment, DesktopEnvironmentUnknown for
	// one this SDK does not know.
	Environment DesktopEnvironment
	// RawEnvironment is the server's environment verbatim.
	RawEnvironment string
	// Resolution is the desktop size in pixels.
	Resolution DesktopResolution
}

type desktopWire struct {
	Environment string                 `json:"environment,omitempty"`
	Resolution  *desktopResolutionWire `json:"resolution,omitempty"`
}

type desktopResolutionWire struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// desktopBody refuses what the contract cannot carry (invalid UTF-8, an axis
// outside the non-negative int32 range); supported environments and
// resolutions are the server's to decide.
func desktopBody(config *DesktopConfig) (*desktopWire, error) {
	if config == nil {
		return nil, nil //nolint:nilnil // No desktop is a valid, omitted option.
	}
	if !utf8.ValidString(string(config.Environment)) {
		return nil, badRequest("Desktop.Environment must be valid UTF-8")
	}
	// Empty is the zero value, the server's default; a whitespace-only value
	// is refused, as the other SDKs refuse every blank environment.
	if config.Environment != "" && createTrim(string(config.Environment)) == "" {
		return nil, badRequest("Desktop.Environment must not be blank")
	}
	body := &desktopWire{Environment: string(config.Environment)}
	if err := body.setResolution(config.Resolution, 0); err != nil {
		return nil, err
	}
	return body, nil
}

func (body *desktopWire) setResolution(resolution *DesktopResolution, minimum int) error {
	if resolution == nil {
		return nil
	}
	for _, axis := range []struct {
		name  string
		value int
	}{{"Width", resolution.Width}, {"Height", resolution.Height}} {
		if axis.value < minimum || int64(axis.value) > math.MaxInt32 {
			bound := "non-negative"
			if minimum == 1 {
				bound = "positive"
			}
			return badRequest("Desktop.Resolution." + axis.name + " must be a " + bound + " 32-bit integer")
		}
	}
	body.Resolution = &desktopResolutionWire{Width: resolution.Width, Height: resolution.Height}
	return nil
}

func parseDesktopSettings(object jsonObject) (*DesktopSettings, error) {
	if !present(object["desktop"]) {
		return nil, nil //nolint:nilnil // Absent when the sandbox has no desktop.
	}
	desktop, err := parseObject(object["desktop"], "sandbox desktop")
	if err != nil {
		return nil, err
	}
	environment, err := field[string](desktop, "environment", true)
	if err != nil {
		return nil, badRequest("sandbox response has an invalid desktop.environment")
	}
	if !present(desktop["resolution"]) {
		return nil, badRequest("sandbox response is missing desktop.resolution")
	}
	resolution, err := parseObject(desktop["resolution"], "sandbox desktop resolution")
	if err != nil {
		return nil, err
	}
	settings := &DesktopSettings{RawEnvironment: environment}
	settings.Environment = DesktopEnvironmentUnknown
	if known := DesktopEnvironment(environment); known == DesktopEnvironmentXFCE || known == DesktopEnvironmentGNOME {
		settings.Environment = known
	}
	for _, axis := range []struct {
		name   string
		target *int
	}{{"width", &settings.Resolution.Width}, {"height", &settings.Resolution.Height}} {
		value, axisErr := integerField(resolution, axis.name, true)
		if axisErr != nil {
			return nil, badRequest("sandbox response has an invalid desktop.resolution." + axis.name)
		}
		// The contract's non-negative int32.
		if value < 0 || value > math.MaxInt32 {
			return nil, badRequest("sandbox response has an invalid desktop.resolution." + axis.name)
		}
		*axis.target = int(value)
	}
	return settings, nil
}
