// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apiclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/daytona/clients/cli/config"
)

func TestGetApiClientDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var mu sync.Mutex
			var followed []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/api/") {
					w.Header().Set("Location", "/elsewhere"+r.URL.Path)
					w.WriteHeader(status)
					return
				}
				mu.Lock()
				followed = append(followed, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{}`))
			}))
			t.Cleanup(server.Close)

			isolatedConfigDir(t)
			t.Setenv(config.DAYTONA_API_URL_ENV_VAR, server.URL+"/api")
			t.Setenv(config.DAYTONA_API_KEY_ENV_VAR, "test-api-key")

			client, err := GetApiClient(nil, nil)
			if err != nil {
				t.Fatalf("GetApiClient() error = %v", err)
			}

			_, res, err := client.SandboxAPI.GetSandbox(context.Background(), "sbx123").Execute()
			if err == nil {
				t.Fatal("a redirect was accepted as a result")
			}
			if handled := HandleErrorResponse(res, err); handled == nil || !strings.Contains(handled.Error(), fmt.Sprint(status)) {
				t.Fatalf("HandleErrorResponse() = %v, want an error naming status %d", handled, status)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(followed) != 0 {
				t.Fatalf("redirect was followed: %q", followed)
			}
		})
	}
}

func TestHandleErrorResponseNamesRedirectStatus(t *testing.T) {
	res := &http.Response{
		StatusCode: http.StatusTemporaryRedirect,
		Status:     "307 Temporary Redirect",
		Body:       io.NopCloser(strings.NewReader("")),
	}

	err := HandleErrorResponse(res, nil)
	if err == nil || !strings.Contains(err.Error(), "307 Temporary Redirect") {
		t.Fatalf("HandleErrorResponse() = %v, want an error naming the redirect status", err)
	}
}
