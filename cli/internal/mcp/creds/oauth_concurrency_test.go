// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import (
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostedOAuthBatchSharesProviderWithoutMutatingClients(t *testing.T) {
	// Given: one authenticated legacy HTTP request can dispatch a parallel batch.
	r := newOAuthRig(t)
	provider, _, err := r.a.Authenticate(t.Context(), AuthenticationRequest{Bearer: r.clientToken(nil)})
	require.NoError(t, err)
	held, err := provider.API(t.Context())
	require.NoError(t, err)
	original := held.Credential
	r.probeRejects.Store(1)
	start := make(chan struct{})
	var wg sync.WaitGroup
	// When: APIs refresh while sandbox calls and project reads share the provider.
	for i := range 16 {
		wg.Go(func() {
			<-start
			if project := provider.Project(); project.ID != testProject {
				t.Errorf("project = %s", project.ID)
			}
			if i%4 == 0 {
				if _, err := provider.Sandbox(t.Context(), "s1"); err != nil {
					t.Error(err)
				}
				return
			}
			client, err := provider.API(t.Context())
			if err != nil {
				t.Error(err)
				return
			}
			if err := client.Do(t.Context(), http.MethodPost, "/probe", nil, struct{}{}, nil); err != nil {
				t.Error(err)
			}
		})
	}
	close(start)
	wg.Wait()
	// Then: the batch shares one mint and leaves previously returned clients intact.
	require.Equal(t, original, held.Credential)
	require.Equal(t, int32(1), r.mintCalls.Load())
	require.Equal(t, int32(13), r.probeCalls.Load())
	require.Equal(t, int32(2), r.projectCalls.Load())
}
