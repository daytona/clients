// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

type guestPath string

func parsePath(value string, limit int) (guestPath, error) {
	if value == "" || !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit {
		return "", &localError{"BAD_REQUEST", "path must be non-empty and within its character limit"}
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029' {
			return "", &localError{"BAD_REQUEST", "path must not contain control, format or line-break characters"}
		}
	}
	return guestPath(value), nil
}

func absolutePath(value string, os OS) bool {
	// Slash-rooted paths are accepted directly by the toolbox on every guest.
	if strings.HasPrefix(value, "/") {
		return true
	}
	if os != OSWindows {
		return false
	}
	if strings.HasPrefix(value, `\\`) {
		return true
	}
	return len(value) >= 3 && ((value[0] >= 'A' && value[0] <= 'Z') || (value[0] >= 'a' && value[0] <= 'z')) &&
		value[1] == ':' && (value[2] == '\\' || value[2] == '/')
}

func (c *call) resolvePath(ctx context.Context, value guestPath) (string, error) {
	if absolutePath(string(value), c.env.OS) {
		return string(value), nil
	}
	info := c.state.sandboxInfo(ctx, c.env)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// A failed read means there is no working directory, as for a sandbox
	// still starting; an absolute path waits for the sandbox like any call.
	base := info.directory
	if base == "" {
		return "", &localError{
			"BAD_REQUEST",
			"the working directory is unavailable, for example while the sandbox starts; give an absolute path",
		}
	}
	if c.env.OS == OSWindows {
		return joinWindowsPath(base, string(value)), nil
	}
	return path.Join(base, string(value)), nil
}
