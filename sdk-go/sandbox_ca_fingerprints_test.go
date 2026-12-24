// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGet_readsTheCACertificateFingerprints(t *testing.T) {
	fingerprints := []string{"ab", "cd"}
	for name, tc := range map[string]struct {
		value    any
		expected []string
		error    bool
	}{
		"listed":     {value: fingerprints, expected: fingerprints},
		"absent":     {},
		"null":       {value: nil},
		"not a list": {value: "ab", error: true},
		"not text":   {value: []any{1}, error: true},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			detail := sandboxFixture("sbx")
			detail["class"] = "macos"
			if name != "absent" {
				detail["ca_certificate_fingerprints"] = tc.value
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /sandboxes/sbx": jsonHandler(t, detail)})
			// When
			sandbox, err := newTestClient(t, fake.Server).Get(t.Context(), "sbx", nil)
			// Then
			if tc.error {
				require.ErrorIs(t, err, ErrBadRequest)
				require.ErrorContains(t, err, "ca_certificate_fingerprints")
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.expected, sandbox.Info().CACertificateFingerprints)
		})
	}
}

func TestMergeBatchItem_keepsTheCACertificateFingerprintsAnItemOmits(t *testing.T) {
	// Given: a full read carrying them, then a batch-wait item without them.
	full := sandboxFixture("sbx")
	full["ca_certificate_fingerprints"] = []string{"ab"}
	raw, err := json.Marshal(full)
	require.NoError(t, err)
	read, err := parseSandbox(raw)
	require.NoError(t, err)
	stopped := sandboxFixture("sbx")
	stopped["status"] = "stopped"
	raw, err = json.Marshal(stopped)
	require.NoError(t, err)
	item, err := parseSandbox(raw)
	require.NoError(t, err)
	// When
	merged := mergeBatchItem(read.info, item)
	// Then
	require.Equal(t, []string{"ab"}, merged.CACertificateFingerprints)
	require.Equal(t, SandboxStateStopped, merged.State)
}
