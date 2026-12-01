// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"cmp"
	"encoding/json"
	"path"
	"regexp"
	"strings"
	"time"
)

var directoryTimestamp = regexp.MustCompile(
	`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`,
)

func parseDirectoryEntry(raw json.RawMessage, base string, os OS) (directoryEntry, error) {
	var wire struct {
		Path       *string `json:"path"`
		Size       *int64  `json:"size"`
		Mode       *string `json:"mode"`
		ModifiedAt *string `json:"modifiedAt"`
		IsDir      *bool   `json:"isDir"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return directoryEntry{}, err
	}
	if wire.Path == nil || wire.Size == nil || wire.Mode == nil || wire.ModifiedAt == nil || wire.IsDir == nil {
		return directoryEntry{}, &localError{"INVALID_RESPONSE", "directory entry is missing a required field"}
	}
	if *wire.Size < 0 {
		return directoryEntry{}, &localError{"INVALID_RESPONSE", "directory entry has a negative size"}
	}
	_, timestampErr := time.Parse(time.RFC3339, *wire.ModifiedAt)
	if timestampErr != nil || !directoryTimestamp.MatchString(*wire.ModifiedAt) {
		return directoryEntry{}, &localError{"INVALID_RESPONSE", "directory entry has an invalid modifiedAt timestamp"}
	}
	relative, err := relativeEntry(base, *wire.Path, os)
	if err != nil {
		return directoryEntry{}, err
	}
	kind := "file"
	switch {
	case *wire.IsDir:
		kind = "directory"
	case strings.HasPrefix(*wire.Mode, "L"):
		kind = "symlink"
	}
	separator := "/"
	if os == OSWindows {
		separator = `\`
	}
	return directoryEntry{
		Path: relative, Type: kind, Size: *wire.Size, ModifiedAt: *wire.ModifiedAt,
		depth: strings.Count(relative, separator),
	}, nil
}

func relativeEntry(base, name string, os OS) (string, error) {
	root, full := base, name
	if os == OSWindows {
		root = strings.ReplaceAll(joinWindowsPath(root, ""), `\`, "/")
		full = strings.ReplaceAll(joinWindowsPath(full, ""), `\`, "/")
	}
	root = strings.TrimSuffix(path.Clean(root), "/") + "/"
	full = path.Clean(full)
	if os == OSWindows {
		parts := strings.SplitN(full, "/", strings.Count(root, "/")+1)
		prefix := strings.Join(parts[:len(parts)-1], "/") + "/"
		if !strings.EqualFold(root, prefix) || parts[len(parts)-1] == "" {
			return "", &localError{"INVALID_RESPONSE", "directory entry is outside the requested directory"}
		}
		return strings.ReplaceAll(parts[len(parts)-1], "/", `\`), nil
	}
	if !strings.HasPrefix(full, root) || len(full) <= len(root) {
		return "", &localError{"INVALID_RESPONSE", "directory entry is outside the requested directory"}
	}
	return full[len(root):], nil
}

func compareEntries(a, b directoryEntry) int {
	if order := cmp.Compare(a.depth, b.depth); order != 0 {
		return order
	}
	return cmp.Compare(a.Path, b.Path)
}

// entryHeap holds the shallowest 500 records with the worst candidate at root.
type entryHeap []directoryEntry

func (h entryHeap) Len() int           { return len(h) }
func (h entryHeap) Less(i, j int) bool { return compareEntries(h[i], h[j]) > 0 }
func (h entryHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }

func (h *entryHeap) Push(value any) {
	entry, ok := value.(directoryEntry)
	if ok {
		*h = append(*h, entry)
	}
}

func (h *entryHeap) Pop() any {
	last := len(*h) - 1
	entry := (*h)[last]
	*h = (*h)[:last]
	return entry
}
