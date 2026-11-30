// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// testSandboxAccessToken is the token answerSandboxAccessTokenMint mints.
const testSandboxAccessToken = "sandbox-access-token-fixture"

// isSandboxAccessTokenMint reports whether r is POST /sandboxes/{id}/access-token.
func isSandboxAccessTokenMint(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/sandboxes/") && strings.HasSuffix(r.URL.Path, "/access-token")
}

// sandboxAccessTokenResponse is a mint response for token, echoing the
// operations of the request body.
func sandboxAccessTokenResponse(token string, expiresAt time.Time, requestBody []byte) string {
	var request struct {
		Operations []string `json:"operations"`
	}
	_ = json.Unmarshal(requestBody, &request)
	if request.Operations == nil {
		request.Operations = []string{"toolbox"}
	}
	out, _ := json.Marshal(map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_at":   expiresAt.UTC().Format(time.RFC3339),
		"operations":   request.Operations,
		"ports":        []int{},
	})
	return string(out)
}

// answerSandboxAccessTokenMint answers a sandbox access token mint with
// testSandboxAccessToken, valid for five minutes, and reports whether r was
// one; handlers of tests that do not look at the toolbox bearer call it
// first.
func answerSandboxAccessTokenMint(w http.ResponseWriter, r *http.Request) bool {
	if !isSandboxAccessTokenMint(r) {
		return false
	}
	body, _ := io.ReadAll(r.Body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, sandboxAccessTokenResponse(testSandboxAccessToken, time.Now().Add(5*time.Minute), body))
	return true
}
