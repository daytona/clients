// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"golang.org/x/sync/errgroup"
)

// ListenConfig keeps the public and operator-only listeners separate.
type ListenConfig struct{ HTTP, Metrics string }

// Run serves until cancellation, draining in-flight calls before releasing state.
// The maximum tool deadline is 615 seconds; the deployment allows 660 to drain.
func (h *Handler) Run(ctx context.Context, config ListenConfig) error {
	var lc net.ListenConfig
	listener, err := lc.Listen(ctx, "tcp", config.HTTP)
	if err != nil {
		return fmt.Errorf("listen for MCP: %w", err)
	}
	servers := []*http.Server{httpServer(h)}
	listeners := []net.Listener{listener}
	if config.Metrics != "" {
		metrics, err := lc.Listen(ctx, "tcp", config.Metrics)
		if err != nil {
			return errors.Join(fmt.Errorf("listen for metrics: %w", err), listener.Close())
		}
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", h.metrics)
		servers = append(servers, httpServer(mux))
		listeners = append(listeners, metrics)
	}
	metricsAddress := ""
	if len(listeners) == 2 {
		metricsAddress = listeners[1].Addr().String()
	}
	h.config.Logger.InfoContext(ctx, "mcp listeners ready",
		slog.String("listen", listener.Addr().String()), slog.String("metrics_listen", metricsAddress))
	group, runCtx := errgroup.WithContext(ctx)
	for i, server := range servers {
		group.Go(func() error {
			err := server.Serve(listeners[i])
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		})
	}
	group.Go(func() error {
		h.warmup(runCtx)
		return nil
	})
	group.Go(func() error {
		<-runCtx.Done()
		drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), 650*time.Second)
		defer cancel()
		draining, drainCtx := errgroup.WithContext(drain)
		for _, server := range servers {
			draining.Go(func() error {
				if err := server.Shutdown(drainCtx); err != nil {
					return errors.Join(err, server.Close())
				}
				return nil
			})
		}
		return draining.Wait()
	})
	return group.Wait()
}

func httpServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 650 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10,
	}
}

func newHTTPTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
		// A process-wide bound on connections per API host, well above what the
		// per-credential call limits need on HTTP/1.1, so many credentials
		// together cannot exhaust connections or file descriptors. HTTP/2
		// multiplexes calls over far fewer connections.
		MaxIdleConns: 128, MaxIdleConnsPerHost: 16, MaxConnsPerHost: 512,
		IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second, ExpectContinueTimeout: time.Second,
		MaxResponseHeaderBytes: 64 << 10,
	}
}
