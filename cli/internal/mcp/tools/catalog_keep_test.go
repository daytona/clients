// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package tools

import (
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFailedResolveKeepsTheOrganizationsCatalog(t *testing.T) {
	// Given: a catalog that is read once, and a sandbox no region has.
	var catalogs atomic.Int32
	runtime := testRuntime(t, func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/regions" {
			catalogs.Add(1)
			_, _ = io.WriteString(w, `{"regions":[{"id":"us","name":"US"}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"NOT_FOUND","message":"not found"}`)
	})
	_, err := runtime.regionClient(t.Context(), "us")
	require.NoError(t, err)
	// When: a lookup fails after reading the catalog, and the catalog is needed again.
	_, err = runtime.Resolve(t.Context(), "missing")
	require.Error(t, err)
	_, err = runtime.regionClient(t.Context(), "us")
	// Then: the stored catalog was kept, not fetched again.
	require.NoError(t, err)
	require.Equal(t, int32(1), catalogs.Load())
}
