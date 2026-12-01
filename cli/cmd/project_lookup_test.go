// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestProjectLifecycleGet_whenUUIDIsNoncanonical_usesCanonicalPath(t *testing.T) {
	const projectID = "abcdefab-cdef-abcd-efab-cdefabcdefab"
	for _, ref := range []string{
		strings.ToUpper(projectID),
		strings.ReplaceAll(projectID, "-", ""),
		"urn:uuid:" + projectID,
		"{" + projectID + "}",
	} {
		t.Run(ref, func(t *testing.T) {
			// Given
			f := newFakeAPI(t)
			d := cfgDir(t)
			oidcProfile(t, d, f.srv.URL, time.Hour)
			path := "/projects/" + projectID + "/lifecycle-policy"
			f.on("GET", path, 200, projectLifecycleFixture())
			// When
			_, errb, code := run(t, d, nil, "-o", "json", "project", "lifecycle", "get", ref)
			// Then
			require.Zero(t, code, errb)
			require.Len(t, f.requests, 1)
			require.Equal(t, path, f.requests[0].Path)
		})
	}
}
