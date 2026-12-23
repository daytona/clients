// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package daytona

import "path/filepath"

// realPath returns path with every link in it resolved.
func realPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}
