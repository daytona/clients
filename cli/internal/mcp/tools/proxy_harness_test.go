// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func daemonRequest(ctx context.Context, daemon *sandboxtest.Daemon, req *http.Request) (*http.Response, error) {
	forward := req.Clone(ctx)
	target := *forward.URL
	target.Path = strings.TrimPrefix(target.Path, "/proxy/s1")
	target.RawPath = ""
	forward.URL = &target
	forward.RequestURI = ""
	forward.Header.Del("Authorization")
	return daemon.Do(ctx, forward, 64<<20, sandboxtools.DoOptions{})
}

func forwardDaemon(t *testing.T, daemon *sandboxtest.Daemon) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, req *http.Request) {
		response, err := daemonRequest(req.Context(), daemon, req)
		if err != nil {
			if req.Context().Err() == nil {
				t.Errorf("forward fake proxy: %v", err)
			}
			w.WriteHeader(502)
			return
		}
		defer response.Body.Close()
		for name, values := range response.Header {
			for _, value := range values {
				w.Header().Add(name, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		if _, err := io.Copy(w, response.Body); err != nil && req.Context().Err() == nil {
			t.Errorf("copy fake proxy answer: %v", err)
		}
	}
}
