// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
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
	info, err := c.workingDirectory(ctx)
	if err != nil {
		return "", err
	}
	return joinWorkingDirectory(info.directory, value, c.env.OS)
}

// joinWorkingDirectory resolves a relative path against base, which is "" when
// there is no working directory.
func joinWorkingDirectory(base string, value guestPath, os OS) (string, error) {
	if os == OSWindows && len(value) >= 2 && value[1] == ':' && unicode.IsLetter(rune(value[0])) {
		// C:dir is relative to drive C's own current directory, not to base.
		return "", &localError{
			"BAD_REQUEST", `a drive-relative path such as C:dir is not supported; give an absolute path such as C:\dir`,
		}
	}
	if base == "" {
		return "", &localError{"BAD_REQUEST", "the working directory is unavailable; give an absolute path"}
	}
	if os == OSWindows {
		return joinWindowsPath(base, string(value)), nil
	}
	return path.Join(base, string(value)), nil
}

// workingDirectory reads the sandbox's metadata for the base of relative
// paths, whose directory is "" when there is none. A failed read by the guest,
// a timeout or a lost connection means there is none. A platform answer given
// before anything reached the sandbox, such as a sandbox that is not running
// or a rejected token, is returned, so the caller can resume the sandbox,
// refresh its token or name the state. A quiet read neither waits for a
// starting sandbox nor wakes one, so its platform answer is first checked by
// repeating the read as an ordinary tool request, whose metadata is returned.
func (c *call) workingDirectory(ctx context.Context) (sandboxInfo, error) {
	info := c.state.sandboxInfo(ctx, c.env)
	if err := ctx.Err(); err != nil {
		return sandboxInfo{}, err
	}
	if !platformAnswer(info.err) {
		return info, nil
	}
	if !c.env.Daemon.QuietReads() {
		return sandboxInfo{}, info.err
	}
	awake, _ := readInfo(ctx, c.env, false)
	if err := ctx.Err(); err != nil {
		return sandboxInfo{}, err
	}
	if platformAnswer(awake.err) {
		return sandboxInfo{}, awake.err
	}
	return awake, nil
}

// platformAnswer reports whether err is the platform's answer for the
// sandbox, given before the request was delivered, rather than a failure of
// the request itself.
func platformAnswer(err error) bool {
	var outcome *OutcomeError
	return errors.As(err, &outcome) && outcome.Delivery == NotDelivered
}
