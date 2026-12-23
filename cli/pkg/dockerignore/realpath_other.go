// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

//go:build !windows

package dockerignore

import "path/filepath"

// RealPath returns path with every link in it resolved.
func RealPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
