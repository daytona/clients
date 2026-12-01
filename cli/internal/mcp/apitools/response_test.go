// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/stretchr/testify/require"
)

type countedResponseBody struct {
	remaining int
	read      int
	closed    bool
}

func (r *countedResponseBody) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.remaining)
	for i := range p[:n] {
		p[i] = 'x'
	}
	r.remaining -= n
	r.read += n
	return n, nil
}

func (r *countedResponseBody) Close() error {
	r.closed = true
	return nil
}

func TestReadResponseBoundsThirtyMiBStreams(t *testing.T) {
	for _, media := range []string{"application/json", "text/plain"} {
		t.Run(media, func(t *testing.T) {
			// Given
			body := &countedResponseBody{remaining: 30 << 20}
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {media}}, Body: body}
			// When
			out, err := readResponse(resp, apiindex.Operation{})
			// Then
			require.Equal(t, responseByteLimit+1, body.read)
			require.False(t, body.closed)
			if media == "application/json" {
				var refusal *ResponseError
				require.ErrorAs(t, err, &refusal)
				require.Equal(t, "RESPONSE_TOO_LARGE", refusal.ErrorCode())
			} else {
				require.NoError(t, err)
				require.True(t, out.Truncated)
				require.NotEmpty(t, out.BodyText)
				require.True(t, fitsResponse(out))
			}
		})
	}
}

func TestReadResponseClassifiesTransportBodyLimit(t *testing.T) {
	for _, media := range []string{"application/json", "text/plain"} {
		t.Run(media, func(t *testing.T) {
			// Given
			body := &countedResponseBody{remaining: 30 << 20}
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {media}},
				Body: sandboxtools.LimitBody(body, responseByteLimit)}
			// When
			out, err := readResponse(resp, apiindex.Operation{})
			// Then
			require.Equal(t, responseByteLimit+1, body.read)
			require.False(t, body.closed)
			if media == "application/json" {
				var refusal *ResponseError
				require.ErrorAs(t, err, &refusal)
				require.Equal(t, "RESPONSE_TOO_LARGE", refusal.Code)
			} else {
				require.NoError(t, err)
				require.True(t, out.Truncated)
				require.True(t, fitsResponse(out))
			}
		})
	}
}

func TestCheckJSONDepthIgnoresEscapedStringDelimiters(t *testing.T) {
	// Given
	encoded, err := json.Marshal(strings.Repeat(`\"[{`, 2000))
	require.NoError(t, err)
	raw := append(append([]byte(`{"text":`), encoded...), '}')
	// When
	err = checkJSONDepth(raw)
	// Then
	require.NoError(t, err)
}

func TestReadResponseRejectsMalformedJSON(t *testing.T) {
	for _, raw := range []string{`{"value":`, `{} {}`, `{"value":NaN}`, "", string([]byte{'"', 0xff, '"'})} {
		t.Run(raw, func(t *testing.T) {
			// Given
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(raw))}
			t.Cleanup(func() { require.NoError(t, resp.Body.Close()) })
			// When
			_, err := readResponse(resp, apiindex.Operation{})
			// Then
			var refusal *ResponseError
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, "INVALID_RESPONSE", refusal.ErrorCode())
		})
	}
}

func TestReadResponseEnforcesDepthBeforeDecoding(t *testing.T) {
	for _, depth := range []int{1000, 1001} {
		t.Run(strings.Repeat("d", depth-999), func(t *testing.T) {
			// Given
			raw := strings.Repeat("[", depth) + "1" + strings.Repeat("]", depth)
			resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(raw))}
			t.Cleanup(func() { require.NoError(t, resp.Body.Close()) })
			// When
			out, err := readResponse(resp, apiindex.Operation{Responses: map[string]*apiindex.Schema{"200": {Open: true}}})
			// Then
			if depth == 1000 {
				require.NoError(t, err)
				require.JSONEq(t, raw, string(out.Body))
			} else {
				var refusal *ResponseError
				require.ErrorAs(t, err, &refusal)
				require.Equal(t, "INVALID_RESPONSE", refusal.Code)
			}
		})
	}
}

func TestReadResponsePreservesStatusAndHeaders(t *testing.T) {
	// Given
	resp := &http.Response{StatusCode: 201, Header: http.Header{
		"Content-Type": {"application/json; charset=utf-8"}, "Etag": {`"v1"`}, "X-Daytona-Trace-Id": {"trace"},
	}, Body: io.NopCloser(strings.NewReader(`{"ok":true}`))}
	t.Cleanup(func() { require.NoError(t, resp.Body.Close()) })
	// When
	out, err := readResponse(resp, apiindex.Operation{Responses: map[string]*apiindex.Schema{"201": {
		Type: "object", Properties: map[string]*apiindex.Schema{"ok": {Type: "boolean"}},
	}}})
	// Then
	require.NoError(t, err)
	require.Equal(t, 201, out.Status)
	require.Equal(t, `"v1"`, out.ETag)
	require.Equal(t, "trace", out.TraceID)
	require.JSONEq(t, `{"ok":true}`, string(out.Body))
}

func TestReadResponseTextFitsSerializedUnicodeBudget(t *testing.T) {
	// Given
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/plain"}},
		Body: io.NopCloser(strings.NewReader(strings.Repeat("😀界<&\n", 10000)))}
	t.Cleanup(func() { require.NoError(t, resp.Body.Close()) })
	// When
	out, err := readResponse(resp, apiindex.Operation{})
	// Then
	require.NoError(t, err)
	raw, err := json.Marshal(out)
	require.NoError(t, err)
	require.LessOrEqual(t, utf8.RuneCount(raw), 20000)
	require.True(t, utf8.ValidString(out.BodyText))
	require.True(t, out.Truncated)
}
