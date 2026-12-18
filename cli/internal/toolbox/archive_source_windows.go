// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"fmt"
	"os"
)

// openArchiveRegular opens a regular entry of a directory being archived.
// Windows has no no-follow open: the entry must still be a regular file, and
// the caller compares the opened file with the one the walk listed.
func openArchiveRegular(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no longer a regular file", name)
	}
	return root.Open(name)
}
