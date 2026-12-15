// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreate_whenCapacityUnitsAreCompatible_sendsExactMiB(t *testing.T) {
	maxGiB, maxMiB := 2.25, int64(2304)
	one, limit := int64(1), int64(math.MaxInt32)
	for _, test := range []struct {
		name      string
		resources Resources
		want      string
		// deprecated is the X-Daytona-Deprecated header the create sends.
		deprecated string
	}{
		{"unset", Resources{}, `{"wait_seconds":0}`, ""},
		{
			"maxima bounds",
			Resources{MemoryMaxMiB: &one, DiskMaxMiB: &limit},
			`{"wait_seconds":0,"memory_max_mib":1,"disk_max_mib":2147483647}`,
			"",
		},
		{
			"bounds",
			Resources{MemoryMiB: 1, DiskMiB: math.MaxInt32},
			`{"wait_seconds":0,"memory_mib":1,"disk_mib":2147483647}`,
			"",
		},
		{
			"maxima",
			Resources{MemoryMaxMiB: &maxMiB, DiskMaxMiB: &maxMiB},
			`{"wait_seconds":0,"memory_max_mib":2304,"disk_max_mib":2304}`,
			"",
		},
		{
			"legacy",
			Resources{MemoryGiB: 1.5, DiskGiB: 10, MemoryMaxGiB: &maxGiB, DiskMaxGiB: &maxGiB},
			`{"wait_seconds":0,"memory_mib":1536,"disk_mib":10240,"memory_max_mib":2304,"disk_max_mib":2304}`,
			"resources-gib",
		},
		{
			"agree",
			Resources{
				MemoryGiB: 1.5, MemoryMiB: 1536, DiskGiB: 10, DiskMiB: 10240,
				MemoryMaxGiB: &maxGiB, MemoryMaxMiB: &maxMiB, DiskMaxGiB: &maxGiB, DiskMaxMiB: &maxMiB,
			},
			`{"wait_seconds":0,"memory_mib":1536,"disk_mib":10240,"memory_max_mib":2304,"disk_max_mib":2304}`,
			"",
		},
		{
			"mixed axes",
			Resources{MemoryMiB: 1537, DiskGiB: 10},
			`{"wait_seconds":0,"memory_mib":1537,"disk_mib":10240}`,
			"resources-gib",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes": jsonHandler(t, map[string]string{"id": "sbx", "status": "running"}),
			})
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.Create(t.Context(), "", &CreateOptions{Wait: NoWait, Resources: &test.resources})
			// Then
			require.NoError(t, err)
			require.JSONEq(t, test.want, string(fake.requests()[0].Body))
			require.Equal(t, test.deprecated, fake.requests()[0].Header.Get("X-Daytona-Deprecated"))
		})
	}
}

func TestCreate_whenMiBCapacityIsInvalid_refusesBeforeAnyRequest(t *testing.T) {
	for _, axis := range []struct {
		name string
		set  func(int64) Resources
	}{
		{"Memory", func(v int64) Resources { return Resources{MemoryMiB: v} }},
		{"Disk", func(v int64) Resources { return Resources{DiskMiB: v} }},
		{"MemoryMax", func(v int64) Resources { return Resources{MemoryMaxMiB: &v} }},
		{"DiskMax", func(v int64) Resources { return Resources{DiskMaxMiB: &v} }},
	} {
		for _, value := range []int64{-1, 0, math.MaxInt32 + 1} {
			if value == 0 && (axis.name == "Memory" || axis.name == "Disk") {
				continue // Non-pointer zero means unset.
			}
			t.Run(axis.name+"/"+strconv.FormatInt(value, 10), func(t *testing.T) {
				// Given
				fake := newFakeServer(t, nil)
				client := newTestClient(t, fake.Server)
				resources := axis.set(value)
				options := CreateOptions{Resources: &resources}
				// When
				_, err := client.Create(t.Context(), "", &options)
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Equal(t, SourceSDK, detail.Source)
				require.Equal(t, http.StatusBadRequest, detail.StatusCode)
				require.Equal(t, "Resources."+axis.name+"MiB must be an integer number of MiB between 1 and 2147483647", detail.Message)
				require.Empty(t, fake.requests())
			})
		}
	}
}

func TestCreate_whenCapacityUnitsDisagree_refusesEveryAxis(t *testing.T) {
	gib, mib := 2.0, int64(1024)
	for _, test := range []struct {
		name      string
		resources Resources
	}{
		{"Memory", Resources{MemoryGiB: gib, MemoryMiB: mib}},
		{"Disk", Resources{DiskGiB: gib, DiskMiB: mib}},
		{"MemoryMax", Resources{MemoryMaxGiB: &gib, MemoryMaxMiB: &mib}},
		{"DiskMax", Resources{DiskMaxGiB: &gib, DiskMaxMiB: &mib}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Given
			fake := newFakeServer(t, nil)
			client := newTestClient(t, fake.Server)
			// When
			_, err := client.Create(t.Context(), "", &CreateOptions{Resources: &test.resources})
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
			require.Contains(t, err.Error(), "Resources."+test.name+"GiB and Resources."+test.name+"MiB disagree; set only Resources."+test.name+"MiB")
			require.Empty(t, fake.requests())
		})
	}
}

func TestCreate_whenBothUnitsAreSet_validatesGiBFirst(t *testing.T) {
	// Given
	fake := newFakeServer(t, nil)
	client := newTestClient(t, fake.Server)
	// When
	_, err := client.Create(t.Context(), "", &CreateOptions{
		Resources: &Resources{MemoryGiB: 1.0001, MemoryMiB: 1024},
	})
	// Then
	require.ErrorIs(t, err, ErrBadRequest)
	require.Contains(t, err.Error(), "Resources.MemoryGiB must convert to whole MiB")
	require.Empty(t, fake.requests())
}

func TestCreateGPU_whenMiBMaximaAreGiven_sendsThemUnchanged(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{"POST /sandboxes/gpu": jsonHandler(t, gpuCreated)})
	client := newTestClient(t, fake.Server)
	memory, disk := int64(16385), int64(math.MaxInt32)
	// When
	_, err := client.CreateGPU(t.Context(), "img_abc", &CreateGPUOptions{
		Resources: &Resources{MemoryMiB: 4097, DiskMiB: 8193, MemoryMaxMiB: &memory, DiskMaxMiB: &disk},
	})
	// Then
	require.NoError(t, err)
	body := gpuRequestBody(t, fake)
	require.Equal(t, []any{4097.0, 8193.0, 16385.0, 2147483647.0},
		[]any{body["memory_mib"], body["disk_mib"], body["memory_max_mib"], body["disk_max_mib"]})
}

func TestCreateMacOS_whenCapacityUnitsAreCompatible_sendsExactMiB(t *testing.T) {
	for _, resources := range []MacOSResources{
		{MemoryMiB: 4096, DiskMiB: 81920},
		{MemoryMiB: math.MaxInt32, DiskMiB: math.MaxInt32},
		{MemoryGiB: 4, DiskGiB: 80},
		{MemoryMiB: 4096, DiskGiB: 80},
		{MemoryGiB: 4, MemoryMiB: 4096, DiskGiB: 80, DiskMiB: 81920},
	} {
		t.Run(strconv.FormatInt(resources.MemoryMiB, 10)+"/"+strconv.FormatInt(resources.DiskMiB, 10), func(t *testing.T) {
			// Given
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes/macos": jsonHandler(t, map[string]string{"id": "mac", "status": "running"}),
			})
			client := newTestClient(t, fake.Server)
			expected := int64(4096)
			disk := int64(81920)
			if resources.MemoryMiB == math.MaxInt32 {
				expected, disk = math.MaxInt32, math.MaxInt32
			}
			// When
			_, err := client.CreateMacOS(t.Context(), "macos", &CreateMacOSOptions{Wait: NoWait, Resources: &resources})
			// Then
			require.NoError(t, err)
			var body struct {
				Memory int64 `json:"memory_mib"`
				Disk   int64 `json:"disk_mib"`
			}
			require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
			require.Equal(t, expected, body.Memory)
			require.Equal(t, disk, body.Disk)
			// Only a GiB size without its MiB twin counts as deprecated use.
			deprecated := ""
			if (resources.MemoryGiB != 0 && resources.MemoryMiB == 0) ||
				(resources.DiskGiB != 0 && resources.DiskMiB == 0) {
				deprecated = "resources-gib"
			}
			require.Equal(t, deprecated, fake.requests()[0].Header.Get("X-Daytona-Deprecated"))
		})
	}
}
