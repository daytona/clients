// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestOrgImageCopy(t *testing.T) {
	for _, tc := range []struct {
		state   string
		code    int
		timeout string
	}{
		{"ready", 0, "30s"}, {"failed", cerr.ExitFailure, "30s"}, {"pending", cerr.ExitTimeout, "20ms"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			f := newFakeAPI(t)
			path := "/orgs/" + testOrgA + "/image-copies"
			f.on("POST", path, 202, map[string]string{"id": "img_dst", "status": "pending"})
			f.on("GET", path+"/img_dst", 200, map[string]string{"id": "img_dst", "status": tc.state})
			out, stderr, code := run(t, cfgDir(t), nil, "--api-url", f.srv.URL, "--api-key", "dtno_static", "--org", testOrgA, "-o", "json", "org", "copy-image", "img_src", "--region", "us", "--source-project", testOrgA, "--destination-project", testRegTokenID, "--name", "release", "--idempotency-key", testProxyTokenID, "--wait", "--timeout", tc.timeout)
			require.Equal(t, tc.code, code, stderr)
			require.Contains(t, out+stderr, "img_dst")
		})
	}
}
