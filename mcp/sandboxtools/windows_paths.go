// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"path"
	"strings"
)

// joinWindowsPath cleans only the rooted tail: a drive or UNC share is a
// volume, never a directory that ".." can remove. Host filepath rules cannot
// do this when the server itself runs on a different operating system.
// This implementation is intentionally built for every host OS.
func joinWindowsPath(base, relative string) string {
	directory := strings.ReplaceAll(base, `\`, "/")
	tail := strings.ReplaceAll(relative, `\`, "/")
	if len(directory) >= 3 && directory[1] == ':' {
		rooted := path.Join(directory[2:], tail)
		return directory[:2] + strings.ReplaceAll(rooted, "/", `\`)
	}
	if strings.HasPrefix(directory, "//") {
		parts := strings.SplitN(directory[2:], "/", 3)
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			root := "/"
			if len(parts) == 3 {
				root += parts[2]
			}
			volume := `\\` + parts[0] + `\` + parts[1]
			return volume + strings.ReplaceAll(path.Join(root, tail), "/", `\`)
		}
	}
	// The toolbox also accepts slash-rooted paths on the current drive.
	// Retain that leading slash instead of producing a drive-relative "\x".
	return path.Join(directory, tail)
}
