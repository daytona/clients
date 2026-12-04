// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"bytes"
	"net/url"
	"path"
	"strings"
)

type file struct {
	data []byte
}

// PutFile seeds a regular file and its parents. It copies data and replaces the
// file atomically. Paths use guest syntax, independent of the test host's OS.
func (d *Daemon) PutFile(name string, data []byte) {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	target, err := d.resolvePath(name)
	if err != nil {
		d.t.Errorf("PutFile: %v", err)
		return
	}
	if writeErr := d.putFile(target, bytes.Clone(data), true); writeErr != nil {
		d.t.Errorf("PutFile: %v", writeErr)
	}
}

// File returns a copy of a file's bytes, or nil when it does not exist.
func (d *Daemon) File(name string) []byte {
	d.t.Helper()
	d.mu.RLock()
	defer d.mu.RUnlock()
	target, err := d.resolvePath(name)
	if err != nil {
		d.t.Errorf("File: %v", err)
		return nil
	}
	if f, exists := d.files[target]; exists {
		return append([]byte{}, f.data...)
	}
	return nil
}

// LinkFile seeds a hard link, for testing atomic replacement versus in-place
// writes. Both paths must be absolute and existing must name a regular file.
func (d *Daemon) LinkFile(existing, link string) {
	d.t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	source, sourceErr := d.resolvePath(existing)
	target, targetErr := d.resolvePath(link)
	if sourceErr != nil || targetErr != nil || d.files[source] == nil || d.directories[target] {
		d.t.Errorf("LinkFile: invalid source or destination")
		return
	}
	if err := d.makeDirectories(parentPath(target)); err != nil {
		d.t.Errorf("LinkFile: %v", err)
		return
	}
	d.files[target] = d.files[source]
	d.pathNames[strings.ToLower(target)] = target
}

func (d *Daemon) putFile(target string, data []byte, atomic bool) *failure {
	if d.directories[target] {
		return &failure{Status: 400, Code: "INVALID_FILE_PATH", Message: "not a regular file"}
	}
	if err := d.makeDirectories(parentPath(target)); err != nil {
		return err
	}
	if current := d.files[target]; current != nil && !atomic {
		current.data = data
	} else {
		d.files[target] = &file{data: data}
	}
	d.pathNames[strings.ToLower(target)] = target
	return nil
}

func (d *Daemon) makeDirectories(target string) *failure {
	var missing []string
	for current := target; !d.directories[current]; current = parentPath(current) {
		if d.files[current] != nil {
			return &failure{Status: 400, Code: "INVALID_FILE_PATH", Message: "parent is not a directory"}
		}
		missing = append(missing, current)
		if current == parentPath(current) {
			break
		}
	}
	for _, current := range missing {
		d.directories[current] = true
		d.pathNames[strings.ToLower(current)] = current
	}
	return nil
}

// resolvePath runs under mu, because rooted Windows paths use the guest drive.
func (d *Daemon) resolvePath(raw string) (string, *failure) {
	invalid := &failure{Status: 400, Code: "INVALID_FILE_PATH", Message: "path must be absolute"}
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", invalid
	}
	windows := windowsPath(raw) || windowsPath(d.info.WorkDir) || windowsPath(d.info.UserHomeDir)
	value := raw
	if windows {
		value = strings.ReplaceAll(raw, `\`, "/")
	}
	volume, rest := splitVolume(value)
	if !strings.HasPrefix(rest, "/") {
		return "", invalid
	}
	if windows && volume == "" {
		volume, _ = splitVolume(strings.ReplaceAll(d.info.WorkDir, `\`, "/"))
		if volume == "" {
			volume, _ = splitVolume(strings.ReplaceAll(d.info.UserHomeDir, `\`, "/"))
		}
	}
	target := volume + path.Clean(rest)
	if windows {
		// Resolve through a folded index, but keep the stored spelling for
		// listings and for children created through differently cased parents.
		for current := target; ; current = parentPath(current) {
			if original, found := d.pathNames[strings.ToLower(current)]; found {
				return original + target[len(current):], nil
			}
			if current == parentPath(current) {
				break
			}
		}
	}
	return target, nil
}

func (d *Daemon) requestedPath(query url.Values) (string, *failure) {
	if !query.Has("path") {
		return "", &failure{Status: 400, Code: "BAD_REQUEST", Message: "missing path"}
	}
	return d.resolvePath(query.Get("path"))
}

func windowsPath(name string) bool {
	return strings.HasPrefix(name, `\\`) || (len(name) >= 2 && name[1] == ':') ||
		strings.HasPrefix(name, "//")
}

func splitVolume(name string) (string, string) {
	if len(name) >= 2 && name[1] == ':' &&
		((name[0] >= 'a' && name[0] <= 'z') || (name[0] >= 'A' && name[0] <= 'Z')) {
		return strings.ToUpper(name[:2]), name[2:]
	}
	if strings.HasPrefix(name, "//") {
		parts := strings.SplitN(strings.TrimPrefix(name, "//"), "/", 3)
		if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
			volume := "//" + parts[0] + "/" + parts[1]
			if len(parts) == 2 {
				return volume, "/"
			}
			return volume, "/" + parts[2]
		}
	}
	return "", name
}

func parentPath(name string) string {
	volume, rest := splitVolume(name)
	return volume + path.Dir(rest)
}

func guestPath(name string, windows bool) string {
	if windows {
		return strings.ReplaceAll(name, "/", `\`)
	}
	return name
}
