// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// ReadMany returns exactly one result per requested path and refuses a bulk
// download response that does not answer the request it was sent for. The
// Python twin is sdk-python/tests/test_bulk_read_response.py.

const bulkContentType = "multipart/form-data; boundary=B"

func bulkFile(path, body string) string {
	return "--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"" + path +
		"\"\r\nContent-Type: application/octet-stream\r\n\r\n" + body + "\r\n"
}

func bulkError(path, code string) string {
	payload, err := json.Marshal(map[string]string{
		"path": path, "code": code, "message": path + ": failed", "source": "DAYTONA_DAEMON",
	})
	if err != nil {
		panic(err)
	}
	return "--B\r\nContent-Disposition: form-data; name=\"error\"; filename=\"" + path +
		"\"\r\nContent-Type: application/json\r\n\r\n" + string(payload) + "\r\n"
}

func bulkResponse(tail string, parts ...string) string {
	return strings.Join(parts, "") + "--B--\r\n" + tail
}

func bulkTexts(files map[string][]byte) map[string]string {
	texts := make(map[string]string, len(files))
	for path, data := range files {
		texts[path] = string(data)
	}
	return texts
}

func TestParseFileMultipart_whenOnePartPerPath_readsThem(t *testing.T) {
	// Given / When
	result, err := parseFileMultipart([]byte(bulkResponse("", bulkFile("/a", "one"), bulkError("/b", "FILE_NOT_FOUND"))),
		bulkContentType, []string{"/a", "/b"})
	// Then
	require.NoError(t, err)
	require.Equal(t, map[string]string{"/a": "one"}, bulkTexts(result.Files))
	require.Len(t, result.Errors, 1)
	require.Equal(t, "/b", result.Errors[0].Path)
}

func TestParseFileMultipart_whenResponseDoesNotAnswerRequest_refuses(t *testing.T) {
	for _, tc := range []struct{ name, body, message string }{
		{"second file part", bulkResponse("", bulkFile("/a", "one"), bulkFile("/a", "two")), "second part for /a"},
		// An error part right after the file part of the same path answers that path only.
		{"file then its error", bulkResponse("", bulkFile("/a", "one"), bulkError("/a", "FILE_READ_FAILED")), "no part for /b"},
		{"error then file", bulkResponse("", bulkError("/a", "FILE_NOT_FOUND"), bulkFile("/a", "one")), "second part for /a"},
		{"two errors", bulkResponse("", bulkError("/a", "FILE_NOT_FOUND"), bulkError("/a", "FILE_NOT_FOUND")), "second part for /a"},
		{"file not requested", bulkResponse("", bulkFile("/a", "one"), bulkFile("/c", "x")), "part for /c, which was not requested"},
		{"error not requested", bulkResponse("", bulkFile("/a", "one"), bulkError("/c", "FILE_NOT_FOUND")), "part for /c, which was not requested"},
		{"missing path", bulkResponse("", bulkFile("/a", "one")), "no part for /b"},
		{"no parts", bulkResponse(""), "no part for /a"},
		{"part after closing", bulkResponse(bulkFile("/c", "x"), bulkFile("/a", "one"), bulkFile("/b", "two")), "data after the closing delimiter"},
		{"bytes after closing", bulkResponse("x", bulkFile("/a", "one"), bulkFile("/b", "two")), "data after the closing delimiter"},
		{"text after closing on its line", bulkFile("/a", "one") + bulkFile("/b", "two") + "--B-- x", "closing delimiter"},
		{"part without a name", bulkResponse("", bulkFile("/a", "one"), "--B\r\nX-Other: 1\r\n\r\nrest\r\n", bulkFile("/b", "two")), "part without a name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// When
			result, err := parseFileMultipart([]byte(tc.body), bulkContentType, []string{"/a", "/b"})
			// Then
			require.Nil(t, result)
			require.ErrorIs(t, err, ErrBadRequest)
			var sdkErr *Error
			require.ErrorAs(t, err, &sdkErr)
			require.Equal(t, "SDK", sdkErr.Source)
			require.Contains(t, sdkErr.Message, tc.message)
		})
	}
}

func TestParseFileMultipart_whenClosingDelimiterEndsBody_isComplete(t *testing.T) {
	for _, closing := range []string{"--B--", "--B--\r\n", "--B-- \t\r\n"} {
		result, err := parseFileMultipart([]byte(bulkFile("/a", "one")+closing), bulkContentType, []string{"/a"})
		require.NoError(t, err, closing)
		require.Equal(t, map[string]string{"/a": "one"}, bulkTexts(result.Files))
	}
}

func TestParseFileMultipart_whenFileFailsWhileSent_reportsOnlyTheError(t *testing.T) {
	// Given / When
	result, err := parseFileMultipart([]byte(bulkResponse("",
		bulkFile("/a", "partial"), bulkError("/a", "FILE_READ_FAILED"), bulkFile("/b", "two"))),
		bulkContentType, []string{"/a", "/b"})
	// Then
	require.NoError(t, err)
	require.Equal(t, map[string]string{"/b": "two"}, bulkTexts(result.Files))
	require.Equal(t, []BulkReadError{{Path: "/a", Message: "/a: failed", Code: "FILE_READ_FAILED", Source: "DAYTONA_DAEMON"}}, result.Errors)
}

func TestParseFileMultipart_whenWindowsSandbox_keysByRequestedPath(t *testing.T) {
	// Given / When
	result, err := parseFileMultipart([]byte(bulkResponse("", bulkFile(`\w\a`, "one"), bulkError(`\w\b`, "FILE_NOT_FOUND"))),
		bulkContentType, []string{"/w/a", "/w/b"})
	// Then
	require.NoError(t, err)
	require.Equal(t, map[string]string{"/w/a": "one"}, bulkTexts(result.Files))
	require.Equal(t, "/w/b", result.Errors[0].Path)

	// A failure while a file is sent matches it in either spelling.
	result, err = parseFileMultipart([]byte(bulkResponse("",
		bulkFile(`\w\a`, "partial"), bulkError("/w/a", "FILE_READ_FAILED"), bulkFile(`\w\b`, "two"))),
		bulkContentType, []string{"/w/a", "/w/b"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"/w/b": "two"}, bulkTexts(result.Files))
	require.Equal(t, []BulkReadError{{Path: "/w/a", Message: "/w/a: failed", Code: "FILE_READ_FAILED", Source: "DAYTONA_DAEMON"}}, result.Errors)

	// Both requested spellings of one path keep their own entries.
	result, err = parseFileMultipart([]byte(bulkResponse("", bulkFile(`\a\b`, "one"), bulkFile(`\a\b`, "two"))),
		bulkContentType, []string{"/a/b", `\a\b`})
	require.NoError(t, err)
	require.Equal(t, map[string]string{`\a\b`: "one", "/a/b": "two"}, bulkTexts(result.Files))

	// A backslash path from another sandbox is its own path.
	result, err = parseFileMultipart([]byte(bulkResponse("", bulkFile(`\a`, "one"), bulkFile("/a", "two"))),
		bulkContentType, []string{"/a", `\a`})
	require.NoError(t, err)
	require.Equal(t, map[string]string{`\a`: "one", "/a": "two"}, bulkTexts(result.Files))
}

func TestParseFileMultipart_whenContentLooksLikeParts_neverChangesAnotherResult(t *testing.T) {
	looksLikeParts := "text\r\n--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"/b\"\r\n\r\nother\r\n" +
		"--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"/c\"\r\n\r\nextra"
	for _, tc := range []struct {
		name  string
		parts []string
		paths []string
	}{
		{"before the real part", []string{bulkFile("/a", looksLikeParts), bulkFile("/b", "real")}, []string{"/a", "/b"}},
		{"after the real part", []string{bulkFile("/b", "real"), bulkFile("/a", looksLikeParts)}, []string{"/b", "/a"}},
		{"early closing delimiter", []string{bulkFile("/a", "text\r\n--B--\r\n"), bulkFile("/b", "real")}, []string{"/a", "/b"}},
		{"error for a file that was read", []string{
			bulkFile("/a", "text\r\n"+strings.TrimSuffix(bulkError("/b", "FILE_NOT_FOUND"), "\r\n")), bulkFile("/b", "real"),
		}, []string{"/a", "/b"}},
		{"ordinary text", []string{bulkFile("/a", "line\r\n--B\r\nnext: line\r\n\r\nmore"), bulkFile("/b", "real")}, []string{"/a", "/b"}},
		{"delimiter line in the middle", []string{bulkFile("/a", "x\r\n--B\r\ny"), bulkFile("/b", "real")}, []string{"/a", "/b"}},
		{"delimiter line at the end", []string{bulkFile("/a", "notes\r\n--B"), bulkFile("/b", "real")}, []string{"/a", "/b"}},
		{"delimiter and header-like line", []string{bulkFile("/a", "notes\r\n--B\r\nTo: x\r\nmore"), bulkFile("/b", "real")}, []string{"/a", "/b"}},
		{"delimiter line before an error part", []string{bulkFile("/a", "x\r\n--B\r\ny"), bulkError("/b", "FILE_NOT_FOUND")}, []string{"/a", "/b"}},
		{"delimiter line at the end before an error part", []string{bulkFile("/a", "notes\r\n--B"), bulkError("/b", "FILE_NOT_FOUND")}, []string{"/a", "/b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseFileMultipart([]byte(bulkResponse("", tc.parts...)), bulkContentType, tc.paths)
			require.ErrorIs(t, err, ErrBadRequest)
		})
	}
}

func TestParseFileMultipart_whenNamedPartOfOtherKind_skipsIt(t *testing.T) {
	// Given a named part of another kind between the two requested files.
	other := "--B\r\nContent-Disposition: form-data; name=\"summary\"\r\n\r\n{}\r\n"
	// When
	result, err := parseFileMultipart([]byte(bulkResponse("", bulkFile("/a", "one"), other, bulkFile("/b", "two"))),
		bulkContentType, []string{"/a", "/b"})
	// Then
	require.NoError(t, err)
	require.Equal(t, map[string]string{"/a": "one", "/b": "two"}, bulkTexts(result.Files))
}

type partHeaderCase struct {
	Name    string `json:"name"`
	Headers string `json:"headers"`
	Path    string `json:"path"`
	Refused string `json:"refused"`
	Latin1  bool   `json:"latin1"`
}

// Go wraps net/textproto's header errors; the other classes match the Python
// and TypeScript messages.
var partHeaderRefusals = map[string]string{
	"unnamed":     "part without a name",
	"headers":     "malformed multipart response",
	"disposition": "invalid multipart content disposition",
	"filename":    "filename",
}

func TestParseFileMultipart_whenPartHeaders_readsThemAsEverySDK(t *testing.T) {
	// Shared with the Python and TypeScript suites.
	data, err := os.ReadFile("../sdk-python/tests/fixtures/bulk-read-part-headers.json")
	if errors.Is(err, os.ErrNotExist) && os.Getenv("DAYTONA_SDK_GO_REQUIRE_FIXTURES") == "" {
		t.Skip("shared fixture is absent from the published module")
	}
	require.NoError(t, err)
	var fixture struct {
		Cases []partHeaderCase `json:"cases"`
	}
	require.NoError(t, json.Unmarshal(data, &fixture))
	require.NotEmpty(t, fixture.Cases)
	for _, tc := range fixture.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			headers := []byte(tc.Headers)
			if tc.Latin1 {
				headers = headers[:0:0]
				for _, char := range tc.Headers {
					headers = append(headers, byte(char))
				}
			}
			body := append(append([]byte("--B\r\n"), headers...), "one\r\n--B--\r\n"...)
			// When
			result, parseErr := parseFileMultipart(body, bulkContentType, []string{tc.Path})
			// Then
			if tc.Refused == "" {
				require.NoError(t, parseErr)
				require.Equal(t, map[string]string{tc.Path: "one"}, bulkTexts(result.Files))
				return
			}
			require.ErrorIs(t, parseErr, ErrBadRequest)
			require.ErrorContains(t, parseErr, partHeaderRefusals[tc.Refused])
		})
	}
}

func TestParseFileMultipart_whenHeaderNameIsLong_readsThePart(t *testing.T) {
	headers := strings.Repeat("X", 500_000) + ": y\r\nContent-Disposition: form-data; name=\"file\"; filename=\"/a\"\r\n\r\n"
	result, err := parseFileMultipart([]byte("--B\r\n"+headers+"one\r\n--B--\r\n"), bulkContentType, []string{"/a"})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"/a": "one"}, bulkTexts(result.Files))
}

func TestReadMany_asksForEachPathOnceAndChecksTheResponse(t *testing.T) {
	// Given a response with a part for a path that was not requested.
	fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /files/bulk-download": func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", bulkContentType)
		if _, err := io.WriteString(w, bulkResponse("", bulkFile("/a", "1"), bulkFile("/c", "3"))); err != nil {
			t.Error(err)
		}
	}})
	fs := newFileTestService(t, fake.Server)
	// When
	result, err := fs.ReadMany(t.Context(), []string{"/a", "/b", "/a"}, nil)
	// Then
	require.Nil(t, result)
	require.ErrorIs(t, err, ErrBadRequest)
	require.ErrorContains(t, err, "part for /c, which was not requested")
	require.JSONEq(t, `{"paths":["/a","/b"]}`, string(fake.requests()[0].Body))
}
