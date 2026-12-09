// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunChecksFiles(t *testing.T) {
	tests := []struct {
		name, current string
		breaking      bool
	}{
		{"compatible", contractFixture, false},
		{"breaking", strings.Replace(contractFixture, "sandbox_example", "sandbox_renamed", 1), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Given
			dir := t.TempDir()
			base, current := filepath.Join(dir, "base.json"), filepath.Join(dir, "current.json")
			require.NoError(t, os.WriteFile(base, []byte(contractFixture), 0o600))
			require.NoError(t, os.WriteFile(current, []byte(tt.current), 0o600))
			var output bytes.Buffer
			// When
			err := run([]string{base, current}, &output)
			// Then
			if tt.breaking {
				var incompatible *compatibilityError
				require.ErrorAs(t, err, &incompatible)
				require.NotEmpty(t, incompatible.changes)
				require.Empty(t, output.String())
			} else {
				require.NoError(t, err)
				require.NotEmpty(t, output.String())
			}
		})
	}
}

func TestRunRejectsMissingArguments(t *testing.T) {
	// Given / When
	err := run(nil, &bytes.Buffer{})
	// Then
	require.ErrorIs(t, err, errUsage)
}

func TestRunReportsFileFailure(t *testing.T) {
	// Given
	missing := filepath.Join(t.TempDir(), "missing.json")
	// When
	err := run([]string{missing, missing}, &bytes.Buffer{})
	// Then
	require.ErrorIs(t, err, os.ErrNotExist)
}

var errTestIO = errors.New("test I/O failure")

type failingIO struct{}

func (failingIO) Read([]byte) (int, error)  { return 0, errTestIO }
func (failingIO) Write([]byte) (int, error) { return 0, errTestIO }

func TestReadContractPreservesReadFailure(t *testing.T) {
	// Given / When
	_, err := readContract(failingIO{})
	// Then
	require.ErrorIs(t, err, errTestIO)
}

func TestRunPreservesWriteFailure(t *testing.T) {
	// Given
	path := filepath.Join(t.TempDir(), "contract.json")
	require.NoError(t, os.WriteFile(path, []byte(contractFixture), 0o600))
	// When
	err := run([]string{path, path}, failingIO{})
	// Then
	require.ErrorIs(t, err, errTestIO)
}
