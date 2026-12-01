// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
)

type fileInfo struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	Mode        string `json:"mode"`
	ModTime     string `json:"modTime"`
	ModifiedAt  string `json:"modifiedAt"`
	IsDir       bool   `json:"isDir"`
	Owner       string `json:"owner"`
	Group       string `json:"group"`
	Permissions string `json:"permissions"`
}

func (d *Daemon) listFiles(w http.ResponseWriter, r *http.Request) {
	depth := 1
	if raw := r.URL.Query().Get("depth"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			d.writeFailure(w, r, &failure{Status: 400, Code: "BAD_REQUEST", Message: "invalid listing depth"})
			return
		}
		depth = parsed
	}
	d.mu.RLock()
	entries, err := d.entries(r.URL.Query(), depth)
	d.mu.RUnlock()
	if err != nil {
		d.writeFailure(w, r, err)
		return
	}
	d.write(w, r, response{status: 200, media: "application/json", body: encode(d, entries)})
}

func (d *Daemon) entries(query url.Values, depth int) ([]fileInfo, *failure) {
	raw := d.info.WorkDir
	if value, present := query["path"]; present {
		raw = value[0]
	}
	target, err := d.resolvePath(raw)
	if err != nil {
		return nil, err
	}
	if listingErr := d.listingError(target, depth); listingErr != nil {
		return nil, listingErr
	}
	prefix := strings.TrimSuffix(target, "/") + "/"
	matches := func(name string) bool {
		relative, child := strings.CutPrefix(name, prefix)
		return child && relative != "" && strings.Count(relative, "/") < depth
	}
	names := make([]string, 0)
	for name := range d.directories {
		if matches(name) {
			names = append(names, name)
		}
	}
	for name := range d.files {
		if matches(name) {
			names = append(names, name)
		}
	}
	if depth > 1 && len(names) > 10000 {
		return nil, &failure{Status: 400, Code: "BAD_REQUEST", Message: "recursive listing exceeds 10000 entries"}
	}
	slices.Sort(names)
	entries := make([]fileInfo, 0, len(names))
	windows := windowsPath(raw) || windowsPath(d.info.WorkDir)
	for _, name := range names {
		entry := fileInfo{
			Name: path.Base(name), Path: guestPath(name, windows),
			Mode: "-rw-r--r--", Permissions: "0644", Owner: "1000", Group: "1000",
			ModTime: "2026-01-01T00:00:00Z", ModifiedAt: "2026-01-01T00:00:00Z",
		}
		if d.directories[name] {
			entry.IsDir, entry.Mode, entry.Permissions = true, "drwxr-xr-x", "0755"
		} else {
			entry.Size = int64(len(d.files[name].data))
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (d *Daemon) listingError(target string, depth int) *failure {
	if status := d.listingFailure[depth]; status != 0 {
		code := "BAD_REQUEST"
		switch status {
		case 403:
			code = "FILE_ACCESS_DENIED"
		case 404:
			code = "FILE_NOT_FOUND"
		}
		return &failure{Status: status, Code: code, Message: http.StatusText(status)}
	}
	if !d.directories[target] {
		if d.files[target] != nil {
			return &failure{Status: 400, Code: "BAD_REQUEST", Message: "not a directory"}
		}
		return &failure{Status: 404, Code: "FILE_NOT_FOUND", Message: "directory not found"}
	}
	return nil
}
