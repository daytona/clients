// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
)

func TestUploadCreatesParentsAndDownloadsExactBytes(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	content := "line one\r\nline two\x00\xff"
	req := uploadRequest(t, "/files/upload?path=/workspace/new/nested/file&atomic=true", oneFile(content))
	// When
	written := exchange(t, d, req)
	downloaded := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/files/download?path=/workspace/new/nested/file", nil))
	// Then
	require.Equal(t, http.StatusOK, written.status)
	require.Empty(t, written.body)
	require.Equal(t, http.StatusOK, downloaded.status)
	require.Equal(t, "application/octet-stream", downloaded.header.Get("Content-Type"))
	require.Equal(t, content, string(downloaded.body))
}

func TestUploadAtomicReplacementPreservesHardLink(t *testing.T) {
	for _, test := range []struct {
		atomic string
		link   string
	}{
		{atomic: "true", link: "original"},
		{atomic: "false", link: "replacement"},
	} {
		t.Run(test.atomic, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.PutFile("/workspace/original", []byte("original"))
			d.LinkFile("/workspace/original", "/workspace/link")
			req := uploadRequest(t, "/files/upload?path=/workspace/original&atomic="+test.atomic, oneFile("replacement"))
			// When
			response := exchange(t, d, req)
			// Then
			require.Equal(t, http.StatusOK, response.status)
			require.Equal(t, []byte("replacement"), d.File("/workspace/original"))
			require.Equal(t, []byte(test.link), d.File("/workspace/link"))
		})
	}
}

func TestAtomicFailureIsOneShot(t *testing.T) {
	for _, test := range []struct {
		status int
		code   string
	}{
		{status: 400, code: "BAD_REQUEST"},
		{status: 409, code: "ATOMIC_UPLOAD_UNSUPPORTED"},
	} {
		t.Run(test.code, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.PutFile("/workspace/a", []byte("old"))
			d.SetAtomicFailure(test.status, test.code)
			// When
			first := exchange(t, d, uploadRequest(t, "/files/upload?path=/workspace/a&atomic=true", oneFile("first")))
			afterRefusal := d.File("/workspace/a")
			second := exchange(t, d, uploadRequest(t, "/files/upload?path=/workspace/a&atomic=true", oneFile("second")))
			// Then
			require.Equal(t, test.status, first.status)
			var envelope struct {
				Code   string `json:"code"`
				Source string `json:"source"`
			}
			require.NoError(t, json.Unmarshal(first.body, &envelope))
			require.Equal(t, test.code, envelope.Code)
			require.Equal(t, "DAYTONA_DAEMON", envelope.Source)
			require.Equal(t, []byte("old"), afterRefusal)
			require.Equal(t, http.StatusOK, second.status)
			require.Equal(t, []byte("second"), d.File("/workspace/a"))
		})
	}
}

func TestUploadRejectsMalformedRequestsWithoutWriting(t *testing.T) {
	for _, test := range []struct {
		name   string
		target string
		parts  []uploadPart
	}{
		{name: "wrong part", parts: []uploadPart{{name: "data", filename: "a", data: []byte("bad")}}},
		{name: "missing filename", parts: []uploadPart{{name: "file", data: []byte("bad")}}},
		{name: "two parts", parts: append(oneFile("bad"), oneFile("extra")...)},
		{name: "empty multipart"},
		{name: "oversized body", parts: oneFile(strings.Repeat("x", 2<<20))},
		{name: "unknown query", target: "/files/upload?path=/workspace/a&offset=3", parts: oneFile("bad")},
		{name: "duplicate path", target: "/files/upload?path=/workspace/a&path=/other", parts: oneFile("bad")},
		{name: "relative file path", target: "/files/upload?path=relative", parts: oneFile("bad")},
		{name: "invalid bool", target: "/files/upload?path=/workspace/a&atomic=1", parts: oneFile("bad")},
		{name: "directory destination", target: "/files/upload?path=/workspace", parts: oneFile("bad")},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.PutFile("/workspace/a", []byte("original"))
			target := test.target
			if target == "" {
				target = "/files/upload?path=/workspace/a"
			}
			// When
			response := exchange(t, d, uploadRequest(t, target, test.parts))
			// Then
			require.Equal(t, http.StatusBadRequest, response.status)
			require.Equal(t, []byte("original"), d.File("/workspace/a"))
		})
	}
}

func TestDownloadIgnoresRangeAndStartsAtZero(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.PutFile("/workspace/a", []byte("0123456789"))
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/files/download?path=/workspace/a", nil)
	req.Header.Set("Range", "bytes=5-7")
	// When
	response := exchange(t, d, req)
	// Then
	require.Equal(t, http.StatusOK, response.status)
	require.Equal(t, "0123456789", string(response.body))
	require.Empty(t, response.header.Get("Content-Range"))
}

func TestWindowsPathsWorkOnAnyHost(t *testing.T) {
	for _, root := range []string{`C:\Users\guest`, `\\server\share\guest`} {
		t.Run(root, func(t *testing.T) {
			// Given
			d := sandboxtest.New(t)
			d.SetInfo(sandboxtest.Info{WorkDir: root, UserHomeDir: root})
			target := root + `\project\file.txt`
			// When
			response := exchange(t, d, uploadRequest(t, "/files/upload?"+url.Values{"path": {target}, "atomic": {"true"}}.Encode(), oneFile("windows")))
			download := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/files/download?"+url.Values{"path": {strings.ReplaceAll(target, `\`, "/")}}.Encode(), nil))
			// Then
			require.Equal(t, http.StatusOK, response.status)
			require.Equal(t, http.StatusOK, download.status)
			require.Equal(t, "windows", string(download.body))
		})
	}
}

func TestInfoAllowsHostileValuesForToolValidation(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.SetInfo(sandboxtest.Info{WorkDir: "relative\n`path`"})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/info", nil))
	// Then
	require.Equal(t, http.StatusOK, response.status)
	require.JSONEq(t, `{"version":"0.0.0-dev","workDir":"relative\n`+"`path`"+`"}`, string(response.body))
}

func TestFolderCreatesAnEmptyDirectoryTree(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	request := httptest.NewRequestWithContext(t.Context(), "POST", "/files/folder?path=/workspace/a/b&mode=0755", nil)
	// When
	created := exchange(t, d, request)
	listed := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/files?path=/workspace/a/b", nil))
	// Then
	require.Equal(t, http.StatusCreated, created.status)
	require.Empty(t, created.body)
	require.Equal(t, http.StatusOK, listed.status)
	require.JSONEq(t, "[]", string(listed.body))
}
