// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package common

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/daytona/clients/cli/config"
)

func TestReadBuildLogsDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var mu sync.Mutex
			var followed []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/build-logs") {
					w.Header().Set("Location", "/elsewhere")
					w.WriteHeader(status)
					return
				}
				mu.Lock()
				followed = append(followed, r.URL.Path+" "+r.Header.Get("Authorization"))
				mu.Unlock()
				_, _ = w.Write([]byte("log line\n"))
			}))
			t.Cleanup(server.Close)

			key := "test-api-key"
			ReadBuildLogs(context.Background(), ReadLogParams{
				Id:           "sbx123",
				ServerUrl:    server.URL + "/api",
				ServerApi:    config.ServerApi{Key: &key},
				ResourceType: ResourceTypeSandbox,
			})

			mu.Lock()
			defer mu.Unlock()
			if len(followed) != 0 {
				t.Fatalf("redirect was followed: %q", followed)
			}
		})
	}
}
