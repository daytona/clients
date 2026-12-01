// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestWindowsFiles_whenRequestCaseDiffersPreserveSpelling(t *testing.T) {
	for _, root := range []string{`C:\Users\Guest`, `\\Server\Share\Guest`} {
		t.Run(root, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.SetInfo(sandboxtest.Info{WorkDir: root})
			d.PutFile(root+`\Project\File.txt`, []byte("original"))
			request := uploadRequest(t, "/files/upload?"+url.Values{
				"path": {strings.ToLower(root + `\PROJECT\FILE.TXT`)}, "atomic": {"true"},
			}.Encode(), oneFile("replacement"))
			// When
			response := exchange(t, d, request)
			// Then
			require.Equal(t, 200, response.status)
			require.Equal(t, []byte("replacement"), d.File(strings.ToUpper(root+`\project\file.txt`)))
			listing := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET",
				"/files?"+url.Values{"path": {strings.ToLower(root + `\project`)}}.Encode(), nil))
			require.Equal(t, 200, listing.status)
			var entries []listedEntry
			require.NoError(t, json.Unmarshal(listing.body, &entries))
			require.Len(t, entries, 1)
			require.Equal(t, root+`\Project\File.txt`, entries[0].Path)
		})
	}
}
