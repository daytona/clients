// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGenerateRejectsIncompleteContractBeforeWritingOutput(t *testing.T) {
	for _, input := range []string{
		`{}`, `null`, `{"openapi":"3.1.0","paths":{}}`,
		`{"openapi":"2.0","info":{"title":"API","version":"1"},"paths":{}}`,
		`{"openapi":"3.1.0","info":{"title":"API","version":"1"}}`,
	} {
		t.Run(input, func(t *testing.T) {
			// Given: an incomplete contract and an existing output artifact.
			root := t.TempDir()
			contract := filepath.Join(root, "contract.json")
			out := filepath.Join(root, "out")
			require.NoError(t, os.WriteFile(contract, []byte(input), 0o600))
			require.NoError(t, os.Mkdir(out, 0o700))
			artifact := filepath.Join(out, "index.json")
			require.NoError(t, os.WriteFile(artifact, []byte("previous"), 0o600))
			// When.
			err := generate(contract, "classification.json", out)
			// Then: invalid input cannot wipe the generated API surface.
			require.ErrorIs(t, err, errInput)
			data, readErr := os.ReadFile(artifact)
			require.NoError(t, readErr)
			require.Equal(t, "previous", string(data))
		})
	}
}
