// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"fmt"
	"net/http"
)

// ComputerUse controls the desktop addon. Obtain it from Sandbox.ComputerUse.
// Operations can return ErrAddonUnavailable or ErrDesktopNotReady.
type ComputerUse struct{ s *Sandbox }

// ComputerUse returns a concurrency-safe desktop automation namespace.
func (s *Sandbox) ComputerUse() *ComputerUse { return &ComputerUse{s: s} }

// Addons returns diagnostics and controls for the addon's individual processes.
func (c *ComputerUse) Addons() *ComputerUseAddons { return &ComputerUseAddons{s: c.s} }

// Mouse returns desktop pointer controls.
func (c *ComputerUse) Mouse() *ComputerUseMouse { return &ComputerUseMouse{s: c.s} }

// Keyboard returns desktop keyboard controls.
func (c *ComputerUse) Keyboard() *ComputerUseKeyboard { return &ComputerUseKeyboard{s: c.s} }

// Screen returns screenshot capture.
func (c *ComputerUse) Screen() *ComputerUseScreen { return &ComputerUseScreen{s: c.s} }

// Displays returns desktop display and window information.
func (c *ComputerUse) Displays() *ComputerUseDisplays { return &ComputerUseDisplays{s: c.s} }

// A11y returns accessibility tree inspection and controls.
func (c *ComputerUse) A11y() *ComputerUseA11y { return &ComputerUseA11y{s: c.s} }

// Recordings returns desktop recording operations.
func (c *ComputerUse) Recordings() *ComputerUseRecordings {
	return &ComputerUseRecordings{s: c.s}
}

// ComputerUseResolution is a desktop size in pixels (1024x768, 1280x720 or 1920x1080):
// the running desktop's size, which ComputerUse.Start / Restart take. The
// settings a sandbox is created with are DesktopConfig / DesktopResolution.
type ComputerUseResolution struct {
	// Width is the horizontal pixel count.
	Width int `json:"width"`
	// Height is the vertical pixel count.
	Height int `json:"height"`
}

// ComputerUseStartOptions selects the desktop settings, kept for later starts
// and restarts. A zero field keeps the last selection.
type ComputerUseStartOptions struct {
	// Resolution is the desktop size: 1024x768, 1280x720 or 1920x1080. Nil
	// keeps the last selection, initially 1280x720 (1024x768 on Windows).
	// macOS refuses it, as does a Windows console that cannot change it.
	Resolution *ComputerUseResolution `json:"resolution,omitempty"`
	// Environment is the Linux desktop environment, xfce or gnome. Empty keeps
	// the last selection, initially xfce. GNOME needs a system layer with
	// GNOME, a successful preflight, at least 4 vCPUs and 8192 MiB. Windows and
	// macOS refuse it. ComputerUseEnvironmentUnknown is refused with
	// ErrBadRequest before any request.
	Environment ComputerUseDesktopEnvironment `json:"environment,omitempty"`
}

func (o *ComputerUseStartOptions) selects() bool {
	return o != nil && (o.Resolution != nil || o.Environment != "")
}

// check refuses ComputerUseEnvironmentUnknown, which only reports an
// environment this release does not know and is never a selection.
func (o *ComputerUseStartOptions) check() error {
	if o != nil && o.Environment == ComputerUseEnvironmentUnknown {
		return badRequest("ComputerUseStartOptions.Environment must be xfce or gnome, not unknown")
	}
	return nil
}

// Start starts the desktop with the selected settings. Starting a running
// desktop with different settings returns ErrConflict; use Restart instead.
// A system layer without GNOME, macOS (either setting) and Windows (an
// environment, or a resolution on a console that cannot change it) return
// ErrUnsupportedOperation; too few resources for GNOME return ErrBadRequest.
//
// With a setting, Start then reads the status once and returns
// ErrUnsupportedOperation when the desktop does not run the requested
// settings, since a guest that predates resolution selection accepts the
// request and ignores it. A status without a resolution is checked against the
// first display, and one without an environment means xfce, the only
// environment of guests that predate the selection. A guest with resolution
// selection but not environment selection refuses an environment with
// ErrUnprocessableEntity. If the read fails, its error is returned although the
// start took effect; starting again with the same settings changes nothing.
func (c *ComputerUse) Start(ctx context.Context, opts *ComputerUseStartOptions) (*ComputerUseLifecycleResult, error) {
	if err := opts.check(); err != nil {
		return nil, err
	}
	spec := toolboxRequest{Method: http.MethodPost, Path: "/computeruse/start"}
	if opts.selects() {
		spec.Body = opts
	}
	raw, err := desktopRead(ctx, c.s, spec)
	if err != nil {
		return nil, err
	}
	result, err := parseDesktopLifecycle(raw)
	if err != nil {
		return nil, err
	}
	if opts.selects() {
		if confirmErr := c.confirmSettings(ctx, opts); confirmErr != nil {
			return nil, confirmErr
		}
	}
	return result, nil
}

// Stop stops the desktop addon processes.
func (c *ComputerUse) Stop(ctx context.Context) (*ComputerUseLifecycleResult, error) {
	raw, err := desktopRead(ctx, c.s, toolboxRequest{Method: http.MethodPost, Path: "/computeruse/stop"})
	if err != nil {
		return nil, err
	}
	return parseDesktopLifecycle(raw)
}

// Restart restarts the desktop and returns once it is ready. The options work
// as in Start and are kept for later starts; nil keeps the current selection.
// Use it to change a running desktop's settings. A concurrent restart with
// different settings returns ErrConflict. With a setting, Restart confirms it
// with one status read, as Start does.
func (c *ComputerUse) Restart(
	ctx context.Context, opts *ComputerUseStartOptions,
) (*ComputerUseRestartResult, error) {
	if err := opts.check(); err != nil {
		return nil, err
	}
	spec := toolboxRequest{Method: http.MethodPost, Path: "/computeruse/restart"}
	if opts.selects() {
		spec.Body = opts
	}
	raw, err := desktopRead(ctx, c.s, spec)
	if err != nil {
		return nil, err
	}
	result, err := parseDesktopRestart(raw)
	if err != nil {
		return nil, err
	}
	if opts.selects() {
		if confirmErr := c.confirmSettings(ctx, opts); confirmErr != nil {
			return nil, confirmErr
		}
	}
	return result, nil
}

// confirmSettings checks the requested settings with one status read: a guest
// that predates resolution selection accepts the request and ignores it.
func (c *ComputerUse) confirmSettings(ctx context.Context, opts *ComputerUseStartOptions) error {
	status, err := c.Status(ctx)
	if err != nil {
		return err
	}
	if opts.Environment != "" {
		runs := status.RawEnvironment
		if status.Environment == "" {
			// No environment reported: a guest that predates the selection runs only xfce.
			runs = string(ComputerUseEnvironmentXFCE)
		}
		if runs != string(opts.Environment) {
			if runs == "" {
				runs = "an unknown environment"
			}
			return newSDKError(CodeUnsupportedOperation, 400, fmt.Sprintf(
				"desktop runs %s, not the requested %s; %s",
				runs, opts.Environment, unappliedSetting("desktop settings")))
		}
	}
	if opts.Resolution == nil {
		return nil
	}
	actual := status.Resolution
	if actual == nil {
		displays, displayErr := c.Displays().Info(ctx)
		if displayErr != nil {
			return displayErr
		}
		if len(displays) > 0 {
			actual = &ComputerUseResolution{Width: displays[0].Width, Height: displays[0].Height}
		}
	}
	if actual != nil && *actual == *opts.Resolution {
		return nil
	}
	runsAt := "an unknown resolution"
	if actual != nil {
		runsAt = formatResolution(*actual)
	}
	return newSDKError(CodeUnsupportedOperation, 400, fmt.Sprintf(
		"desktop runs at %s, not the requested %s; %s",
		runsAt, formatResolution(*opts.Resolution), unappliedSetting("resolution selection")))
}

// unappliedSetting names the two reasons a desktop does not run a setting the
// start or restart just accepted. Only a guest that predates every desktop
// setting ignores an environment; a later one refuses it.
func unappliedSetting(predates string) string {
	return "a guest that predates " + predates + " ignores it, or another start or restart changed it"
}

func formatResolution(r ComputerUseResolution) string {
	return fmt.Sprintf("%dx%d", r.Width, r.Height)
}

// Status observes desktop readiness, including the cause of a failed session.
func (c *ComputerUse) Status(ctx context.Context) (*ComputerUseStatus, error) {
	raw, err := desktopRead(ctx, c.s, toolboxRequest{Path: "/computeruse/status"})
	if err != nil {
		return nil, err
	}
	return parseDesktopStatus(raw)
}

// ParseComputerUseStatus decodes a computer-use status response body (the
// JSON the toolbox returns for GET /computeruse/status) exactly as
// [ComputerUse.Status] does, for applications that reach the toolbox through
// their own transport. A body that breaks the contract returns an [*Error]
// with code BAD_REQUEST and source SDK.
func ParseComputerUseStatus(body []byte) (*ComputerUseStatus, error) {
	if err := checkJSON(body); err != nil {
		return nil, err
	}
	return parseDesktopStatus(JSONValue(body))
}

func desktopRead(ctx context.Context, sandbox *Sandbox, spec toolboxRequest) (JSONValue, error) {
	var raw JSONValue
	spec.Result = &raw
	if err := sandbox.toolbox().do(ctx, spec); err != nil {
		return nil, err
	}
	return raw, nil
}
