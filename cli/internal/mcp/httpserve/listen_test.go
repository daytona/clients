// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type listenerEvents struct {
	slog.Handler
	ready chan ListenConfig
}

func (h listenerEvents) Handle(ctx context.Context, record slog.Record) error {
	var addresses ListenConfig
	record.Attrs(func(attribute slog.Attr) bool {
		switch attribute.Key {
		case "listen":
			addresses.HTTP = attribute.Value.String()
		case "metrics_listen":
			addresses.Metrics = attribute.Value.String()
		}
		return true
	})
	if addresses.HTTP != "" {
		h.ready <- addresses
	}
	return h.Handler.Handle(ctx, record)
}

func TestListenersServeHealthAndSeparateMetricsThenDrain(t *testing.T) {
	// Given: both listeners bind OS-selected ports, announced by a startup event.
	api := httptest.NewServer(http.HandlerFunc(keyAPI))
	defer api.Close()
	ready := make(chan ListenConfig, 1)
	config := testConfig(api.URL)
	config.Policy.Listen = "127.0.0.1:0"
	config.Logger = slog.New(listenerEvents{Handler: slog.NewJSONHandler(io.Discard, nil), ready: ready})
	handler, err := New(t.Context(), config)
	require.NoError(t, err)
	defer handler.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- handler.Run(ctx, ListenConfig{HTTP: "127.0.0.1:0", Metrics: "127.0.0.1:0"}) }()
	var addresses ListenConfig
	select {
	case addresses = <-ready:
	case err := <-done:
		t.Fatalf("server did not start: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("server did not announce its listeners")
	}
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	// When: drive the actual TCP listeners, then request graceful shutdown.
	for _, endpoint := range []struct {
		url    string
		status int
	}{
		{"http://" + addresses.HTTP + "/readyz", http.StatusOK},
		{"http://" + addresses.HTTP + "/metrics", http.StatusNotFound},
		{"http://" + addresses.Metrics + "/metrics", http.StatusOK},
		{"http://" + addresses.Metrics + "/mcp", http.StatusNotFound},
	} {
		response, err := client.Get(endpoint.url)
		require.NoError(t, err)
		_, readErr := io.Copy(io.Discard, response.Body)
		require.NoError(t, response.Body.Close())
		require.NoError(t, readErr)
		require.Equal(t, endpoint.status, response.StatusCode, endpoint.url)
	}
	cancel()
	// Then.
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("listeners did not drain")
	}
}
