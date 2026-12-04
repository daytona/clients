// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"bytes"
	"mime/multipart"
	"net/http/httptest"
	"net/textproto"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestUploadSkipsUnnamedParts(t *testing.T) {
	for _, position := range []string{"before", "after"} {
		t.Run(position, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			var body bytes.Buffer
			writer := multipart.NewWriter(&body)
			for _, kind := range []string{"before", "file", "after"} {
				if kind != "file" && kind != position {
					continue
				}
				header := textproto.MIMEHeader{}
				if kind == "file" {
					header.Set("Content-Disposition", `form-data; name="file"; filename="a"`)
				}
				part, err := writer.CreatePart(header)
				require.NoError(t, err)
				_, err = part.Write([]byte(kind))
				require.NoError(t, err)
			}
			require.NoError(t, writer.Close())
			request := httptest.NewRequestWithContext(t.Context(), "POST", "/files/upload?path=/workspace/a", &body)
			request.Header.Set("Content-Type", writer.FormDataContentType())
			// When
			response := exchange(t, d, request)
			// Then
			require.Equal(t, 200, response.status)
			require.Equal(t, []byte("file"), d.File("/workspace/a"))
		})
	}
}
