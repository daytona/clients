// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package mgmt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	api "github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/cerr"
)

func TestCheckPath(t *testing.T) {
	for _, path := range []string{"/orgs", "/orgs/abc/regions/r-1", "/orgs/a/regions/..x", "/orgs/a/regions/" + "%2E%2E%2Fx", "/orgs/a/roles/.hidden"} {
		if err := checkPath(path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	for _, path := range []string{"/orgs//regions", "/orgs/a/regions/", "/orgs/a/regions/.", "/orgs/a/regions/..", "/orgs/a/regions/%2E%2E", "/orgs/%20/regions", "/orgs/a/regions/%2e"} {
		if err := checkPath(path); cerr.ExitCode(err) != cerr.ExitUsage {
			t.Errorf("%s: want a usage error, got %v", path, err)
		}
	}
}

// Every management helper refuses a blank, "." or ".." id before any request.
func TestHelpersRefuseDotAndBlankSegmentsBeforeAnyRequest(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c := api.New(srv.URL, "k", "test")
	ctx := context.Background()
	for _, bad := range []string{"", " ", ".", ".."} {
		calls := map[string]func() error{
			"GetOrgRegion":            func() error { _, err := GetOrgRegion(ctx, c, "org", bad); return err },
			"DeleteOrgRegion":         func() error { return DeleteOrgRegion(ctx, c, bad, "r") },
			"RegionRunnersPage":       func() error { _, err := RegionRunnersPage(ctx, c, "org", bad, "", 0); return err },
			"SetRegionRunnerCordon":   func() error { _, err := SetRegionRunnerCordon(ctx, c, "org", "r", bad, true); return err },
			"DeleteProxyToken":        func() error { return DeleteProxyToken(ctx, c, "org", "r", bad) },
			"DeleteRegistrationToken": func() error { return DeleteRegistrationToken(ctx, c, "org", "r", bad) },
			"GetOrgRole":              func() error { _, err := GetOrgRole(ctx, c, "org", bad); return err },
			"DeleteOrgRole":           func() error { return DeleteOrgRole(ctx, c, "org", bad) },
			"RemoveMember":            func() error { return RemoveMember(ctx, c, "org", bad) },
			"RevokeInvitation":        func() error { return RevokeInvitation(ctx, c, "org", bad) },
			"GetOrg":                  func() error { _, err := GetOrg(ctx, c, bad); return err },
			"ProjectMembersPage":      func() error { _, err := ProjectMembersPage(ctx, c, bad, "", 0); return err },
		}
		for name, call := range calls {
			if err := call(); cerr.ExitCode(err) != cerr.ExitUsage {
				t.Errorf("%s(%q): want a usage error, got %v", name, bad, err)
			}
		}
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("%d requests sent", n)
	}
}
