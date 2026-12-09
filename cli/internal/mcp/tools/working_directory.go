// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"errors"
	"net/http"
	"path"
	"sync"
	"time"

	gen "github.com/daytona/clients/cli/gen/api"
	tbgen "github.com/daytona/clients/cli/gen/toolbox"
)

// WorkingDirectory is cached guest metadata, never authorization. An empty Path
// records an unavailable directory; class and route prevent reuse after migration.
type WorkingDirectory struct {
	Path       string
	class      gen.SandboxClass
	route      string
	generation *byte
	pending    bool
}

// Cache mutations share this lock across connections using the same cache.
// Network reads never hold it; generations live only in the bounded cache.
var directoryCacheMu sync.Mutex

// workingDirectory requires detail from this call's authenticated Resolve.
func (r *Runtime) workingDirectory(ctx context.Context, detail gen.Sandbox) (string, error) {
	directoryCacheMu.Lock()
	entry, cached := r.Workdirs.Get(detail.Id)
	if cached && !entry.pending && entry.class == detail.Class && entry.route == value(detail.ToolboxProxyUrl) {
		directoryCacheMu.Unlock()
		if entry.Path == "" {
			return "", invalid("sandbox working directory is unavailable; give an absolute path")
		}
		return entry.Path, nil
	}
	entry = WorkingDirectory{class: detail.Class, route: value(detail.ToolboxProxyUrl), generation: new(byte), pending: true}
	r.Workdirs.Set(detail.Id, entry, time.Now().Add(10*time.Minute))
	directoryCacheMu.Unlock()
	store := func(ttl time.Duration) {
		directoryCacheMu.Lock()
		defer directoryCacheMu.Unlock()
		current, ok := r.Workdirs.Get(detail.Id)
		if ok && current.generation == entry.generation {
			entry.pending = false
			r.Workdirs.Set(detail.Id, entry, time.Now().Add(ttl))
		}
	}
	readCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	info, err := metadata[tbgen.InfoResponse](readCtx, r, metadataRequest{Sandbox: detail.Id, Path: "/info"})
	if err != nil {
		var guest *metadataGuestError
		if readCtx.Err() == nil && errors.As(err, &guest) && guest.status != http.StatusUnauthorized && guest.status != http.StatusForbidden {
			store(30 * time.Second)
		}
		return "", err
	}
	directory := info.WorkDir
	if detail.Class == "macos" || directory == "/" || directory == "/root" {
		directory = value(info.UserHomeDir)
	}
	if !path.IsAbs(directory) || !validLinkPath(directory, 256) {
		store(30 * time.Second)
		return "", invalid("sandbox working directory is unavailable; give an absolute path")
	}
	entry.Path = directory
	store(10 * time.Minute)
	return directory, nil
}
