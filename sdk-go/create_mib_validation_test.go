// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"math"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateMacOS_whenMiBCapacityIsInvalid_refusesBeforeAnyRequest(t *testing.T) {
	for _, test := range []struct {
		name      string
		resources MacOSResources
		field     string
	}{
		{"negative memory", MacOSResources{MemoryMiB: -1}, "MemoryMiB"},
		{"memory floor", MacOSResources{MemoryMiB: 4095}, "MemoryMiB"},
		{"memory overflow", MacOSResources{MemoryMiB: math.MaxInt32 + 1}, "MemoryMiB"},
		{"negative disk", MacOSResources{DiskMiB: -1}, "DiskMiB"},
		{"disk floor", MacOSResources{DiskMiB: 81919}, "DiskMiB"},
		{"disk overflow", MacOSResources{DiskMiB: math.MaxInt32 + 1}, "DiskMiB"},
		{"memory disagreement", MacOSResources{MemoryGiB: 8, MemoryMiB: 4096}, "MemoryGiB and Resources.MemoryMiB disagree"},
		{"disk disagreement", MacOSResources{DiskGiB: 160, DiskMiB: 81920}, "DiskGiB and Resources.DiskMiB disagree"},
		{"invalid GiB with MiB", MacOSResources{MemoryGiB: 1, MemoryMiB: 4096}, "MemoryGiB must convert"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, nil)
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.CreateMacOS(t.Context(), "macos", &CreateMacOSOptions{Resources: &test.resources})
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.Contains(t, err.Error(), "Resources."+test.field)
			require.Empty(t, fake.requests())
		})
	}
}

func TestCreateGPUAndFromBuild_whenMiBCapacityIsInvalid_refuseBeforeAnyRequest(t *testing.T) {
	for name, call := range map[string]func(*Client) (*Sandbox, error){
		"gpu": func(c *Client) (*Sandbox, error) {
			return c.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{Resources: &Resources{MemoryMiB: -1}})
		},
		"from build": func(c *Client) (*Sandbox, error) {
			return c.CreateFromBuild(t.Context(), NewImageBuilder("alpine"), &CreateFromBuildOptions{
				CreateOptions: CreateOptions{Resources: &Resources{DiskMiB: math.MaxInt32 + 1}},
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{})
			client := newTestClient(t, fake.Server)
			// When
			_, err := call(client)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.Empty(t, fake.requests())
		})
	}
}
