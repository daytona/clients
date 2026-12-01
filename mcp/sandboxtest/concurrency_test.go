// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/mcp/v2/sandboxtest"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

func TestDoPropagatesCancellationBeforeHeaders(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	entered, stopped := make(chan struct{}), make(chan struct{})
	d.Handle("GET /held", func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(stopped)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/held", nil)
	go func() {
		response, err := d.Do(ctx, req, 1024, sandboxtools.DoOptions{})
		if response != nil {
			err = errors.Join(err, response.Body.Close())
		}
		done <- err
	}()
	<-entered
	// When
	cancel()
	// Then
	require.ErrorIs(t, <-done, context.Canceled)
	<-stopped
}

func TestDoPropagatesCancellationDuringBody(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	stopped := make(chan struct{})
	d.Handle("GET /held", func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
			return
		}
		<-r.Context().Done()
		close(stopped)
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(t.Context(), "GET", "/held", nil)
	response, err := d.Do(ctx, req, 1024, sandboxtools.DoOptions{})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	// When
	cancel()
	_, err = io.ReadAll(response.Body)
	// Then
	require.ErrorIs(t, err, context.Canceled)
	<-stopped
}

func TestFixtureMethodsAreConcurrent(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	workers := sync.WaitGroup{}
	// When
	for worker := range 8 {
		workers.Go(func() {
			for i := range 10 {
				d.SetQuietReads(i%2 == 0)
				d.QuietReads()
				d.SetOutcome(func(*http.Request) *sandboxtools.OutcomeError { return nil })
				d.SetInfo(sandboxtest.Info{WorkDir: "/workspace", UserHomeDir: "/root"})
				d.PutFile("/workspace/shared", []byte{byte(worker)})
				d.File("/workspace/shared")
				d.SetAtomicFailure(409, "ATOMIC_UPLOAD_UNSUPPORTED")
				d.SetListingFailure(3, 403)
				req := httptest.NewRequestWithContext(t.Context(), "GET", "/info", nil)
				response, err := d.Do(t.Context(), req, 1024, sandboxtools.DoOptions{})
				if err != nil {
					t.Error(err)
					return
				}
				if _, readErr := io.Copy(io.Discard, response.Body); readErr != nil {
					t.Error(readErr)
				}
				if closeErr := response.Body.Close(); closeErr != nil {
					t.Error(closeErr)
				}
				d.Requests()
			}
		})
	}
	workers.Wait()
	// Then
	require.Len(t, d.Requests(), 80)
}

func TestExtensionsOverrideBuiltins(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.Handle("GET /info", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/info", nil))
	// Then
	require.Equal(t, http.StatusTeapot, response.status)
}

func TestExtensionPatternsPopulatePathValues(t *testing.T) {
	// Given
	d := sandboxtest.New(t)
	d.Handle("GET /custom/{id}", func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.WriteString(w, r.PathValue("id")); err != nil {
			t.Error(err)
		}
	})
	// When
	response := exchange(t, d, httptest.NewRequestWithContext(t.Context(), "GET", "/custom/example", nil))
	// Then
	require.Equal(t, "example", string(response.body))
}
