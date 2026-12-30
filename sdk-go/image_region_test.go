// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// withoutRegions is a wire image or snapshot as the API will return it once it
// stops reporting regions; explicit nulls read the same.
func withoutRegions(wire map[string]any, null bool) map[string]any {
	delete(wire, "region_id")
	delete(wire, "region_ids")
	if null {
		wire["region_id"], wire["region_ids"] = nil, nil
	}
	return wire
}

func TestImageGet_whenRegionsAreNotReturned(t *testing.T) {
	for name, null := range map[string]bool{"absent": false, "null": true} {
		t.Run(name, func(t *testing.T) {
			// Given image details, a list and a search without region fields.
			detail := withoutRegions(imageFixture("img", "ready"), null)
			item := withoutRegions(imageFixture("img", "ready"), null)
			item["cursor"] = "c"
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /images/img": jsonHandler(t, detail),
				"GET /images/search": jsonHandler(t, map[string]any{
					"images": []any{item}, "total": 1, "total_relation": "eq",
				}),
			})
			client := newTestClient(t, fake.Server)
			// When reading them.
			image, err := client.Images().Get(t.Context(), "img", nil)
			require.NoError(t, err)
			page, err := client.Images().List(t.Context(), nil)
			require.NoError(t, err)
			// Then the images parse with an empty region and nil regions.
			require.Len(t, page.Items, 1)
			for _, got := range []*Image{image, &page.Items[0]} {
				require.Equal(t, "img", got.ID)
				require.Empty(t, got.Region)
				require.Nil(t, got.AvailableIn)
			}
		})
	}
}

func TestSnapshotsGet_whenRegionsAreNotReturned(t *testing.T) {
	for name, null := range map[string]bool{"absent": false, "null": true} {
		t.Run(name, func(t *testing.T) {
			// Given a snapshot detail and a search without region fields.
			detail := withoutRegions(snapshotFixture("snap", "ready"), null)
			item := withoutRegions(snapshotFixture("snap", "ready"), null)
			item["cursor"] = "c"
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /snapshots/snap": jsonHandler(t, detail),
				"GET /snapshots/search": jsonHandler(t, map[string]any{
					"snapshots": []any{item}, "total": 1, "total_relation": "eq",
				}),
			})
			client := newTestClient(t, fake.Server)
			// When reading them.
			snapshot, err := client.Snapshots().Get(t.Context(), "snap", nil)
			require.NoError(t, err)
			page, err := client.Snapshots().List(t.Context(), nil)
			require.NoError(t, err)
			// Then the snapshots parse with an empty region and nil regions.
			require.Len(t, page.Items, 1)
			for _, got := range []*Snapshot{snapshot, &page.Items[0]} {
				require.Equal(t, "snap", got.ID)
				require.Empty(t, got.Region)
				require.Nil(t, got.AvailableIn)
			}
		})
	}
}

// imageSubmission runs call against an API that reuses every upload and
// returns the bodies of the upload declaration, when there was one, and of the
// image submission, and the deprecated inputs the submission declares.
func imageSubmission(
	t *testing.T, call func(client *Client) error,
) (declaration, submission map[string]any, deprecated string) {
	t.Helper()
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /build-contexts": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			region := any("default-region")
			if builder, named := body["builder_sandbox"].(map[string]any); named {
				region = builder["region_id"]
			}
			writeJSON(t, w, map[string]any{"id": "ctx", "state": "ready", "parts": []any{}, "region_id": region})
		},
		"POST /images":    jsonHandler(t, map[string]string{"id": "img"}),
		"GET /images/img": jsonHandler(t, imageFixture("img", "ready")),
	})
	require.NoError(t, call(newTestClient(t, fake.Server)))
	for _, request := range fake.requests() {
		// An image's region travels in the body only, never as create's header.
		require.NotContains(t, request.Header, "X-Daytona-Region")
		switch request.Path {
		case "/build-contexts":
			require.NoError(t, json.Unmarshal(request.Body, &declaration))
			require.NotContains(t, request.Header, "X-Daytona-Deprecated")
		case "/images":
			require.NoError(t, json.Unmarshal(request.Body, &submission))
			deprecated = request.Header.Get("X-Daytona-Deprecated")
		}
	}
	return declaration, submission, deprecated
}

func TestImages_whenTheBuilderRegionIsNamed(t *testing.T) {
	directory := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(directory, "Dockerfile"), []byte("FROM alpine\n"), 0o600))
	archive := []byte("archive bytes")
	calls := map[string]func(*Client, BuildImageOptions) error{
		"pull": func(c *Client, o BuildImageOptions) error {
			_, err := c.Images().Pull(t.Context(), "alpine", &PullImageOptions{BuildImageOptions: o})
			return err
		},
		"build": func(c *Client, o BuildImageOptions) error {
			_, err := c.Images().Build(t.Context(), NewImageBuilder("alpine").RunCommands("true"), &o)
			return err
		},
		"build with local files": func(c *Client, o BuildImageOptions) error {
			builder := NewImageBuilder("alpine").AddLocalFile(filepath.Join(directory, "Dockerfile"), "/copied")
			_, err := c.Images().Build(t.Context(), builder, &o)
			return err
		},
		"context": func(c *Client, o BuildImageOptions) error {
			_, err := c.Images().BuildFromContext(t.Context(), directory, &BuildFromContextOptions{BuildImageOptions: o})
			return err
		},
		"context reader": func(c *Client, o BuildImageOptions) error {
			_, err := c.Images().BuildFromContextReader(t.Context(), bytes.NewReader(archive), int64(len(archive)),
				&BuildFromContextOptions{BuildImageOptions: o})
			return err
		},
	}
	options := map[string]struct {
		options    BuildImageOptions
		deprecated string
	}{
		"builder option":    {BuildImageOptions{BuilderSandbox: BuilderSandbox{Region: "eu"}}, "none"},
		"deprecated option": {BuildImageOptions{Region: "eu"}, "image-region"},
		"both the same":     {BuildImageOptions{Region: "eu", BuilderSandbox: BuilderSandbox{Region: "eu"}}, "image-region"},
	}
	for callName, call := range calls {
		for optionName, option := range options {
			t.Run(callName+"/"+optionName, func(t *testing.T) {
				// When the region is named by either option.
				declaration, submission, deprecated := imageSubmission(t,
					func(client *Client) error { return call(client, option.options) })
				// Then the declaration and the submission carry it once, under the
				// builder, and the submission declares the deprecated option.
				require.Equal(t, map[string]any{"region_id": "eu"}, submission["builder_sandbox"])
				require.NotContains(t, submission, "region_id")
				require.Equal(t, option.deprecated, deprecated)
				if declaration != nil {
					require.Equal(t, map[string]any{"region_id": "eu"}, declaration["builder_sandbox"])
					require.NotContains(t, declaration, "region_id")
				}
			})
		}
		for optionName, option := range map[string]BuildImageOptions{
			"different": {Region: "us", BuilderSandbox: BuilderSandbox{Region: "eu"}},
			"default":   {Region: "eu", BuilderSandbox: BuilderSandbox{Region: "local"}},
			"padded":    {BuilderSandbox: BuilderSandbox{Region: " eu"}},
		} {
			t.Run(callName+"/refused/"+optionName, func(t *testing.T) {
				// Given regions that disagree or cannot be sent.
				fake := newFakeServer(t, nil)
				// When calling.
				err := call(newTestClient(t, fake.Server), option)
				// Then the call is refused before any request.
				require.ErrorIs(t, err, ErrBadRequest)
				require.ErrorContains(t, err, "BuilderSandbox.Region")
				require.Empty(t, fake.requests())
			})
		}
		for optionName, option := range map[string]struct {
			options    BuildImageOptions
			deprecated string
		}{
			"none":                  {BuildImageOptions{}, "none"},
			"blank builder":         {BuildImageOptions{BuilderSandbox: BuilderSandbox{Region: "   "}}, "none"},
			"local builder":         {BuildImageOptions{BuilderSandbox: BuilderSandbox{Region: " local "}}, "none"},
			"upper-case builder":    {BuildImageOptions{BuilderSandbox: BuilderSandbox{Region: " LOCAL "}}, "none"},
			"blank deprecated":      {BuildImageOptions{Region: "   "}, "image-region"},
			"local deprecated":      {BuildImageOptions{Region: " local "}, "image-region"},
			"upper-case deprecated": {BuildImageOptions{Region: " LOCAL "}, "image-region"},
			"both, different words": {BuildImageOptions{Region: "local", BuilderSandbox: BuilderSandbox{Region: "  "}}, "image-region"},
		} {
			t.Run(callName+"/default region/"+optionName, func(t *testing.T) {
				// When the options select the default region.
				declaration, submission, deprecated := imageSubmission(t,
					func(client *Client) error { return call(client, option.options) })
				// Then no region is requested; an uploaded build names the upload's own.
				require.Equal(t, option.deprecated, deprecated)
				require.NotContains(t, submission, "region_id")
				if declaration == nil {
					require.NotContains(t, submission, "builder_sandbox")
					return
				}
				require.NotContains(t, declaration, "region_id")
				require.NotContains(t, declaration, "builder_sandbox")
				require.Equal(t, map[string]any{"region_id": "default-region"}, submission["builder_sandbox"])
			})
		}
	}
}

func TestCreate_whenTheImageRegionIsEmpty(t *testing.T) {
	// Given an image and a snapshot whose regions the API did not return.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /images/img":               jsonHandler(t, withoutRegions(imageFixture("img", "ready"), false)),
		"GET /snapshots/snap":           jsonHandler(t, withoutRegions(snapshotFixture("snap", "ready"), false)),
		"POST /sandboxes":               jsonHandler(t, map[string]string{"id": "sbx-a", "status": "running"}),
		"POST /sandboxes/from-snapshot": jsonHandler(t, map[string]string{"id": "sbx-b", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)
	image, err := client.Images().Get(t.Context(), "img", nil)
	require.NoError(t, err)
	snapshot, err := client.Snapshots().Get(t.Context(), "snap", nil)
	require.NoError(t, err)
	// When code copies the empty region into a create and a restore.
	_, err = client.Create(t.Context(), image.ID, &CreateOptions{Region: image.Region, Wait: NoWait})
	require.NoError(t, err)
	_, err = client.CreateFromSnapshot(t.Context(), snapshot.ID,
		&CreateFromSnapshotOptions{Region: snapshot.Region, Wait: NoWait})
	require.NoError(t, err)
	// Then neither request names a region.
	creates := 0
	for _, request := range fake.requests() {
		if request.Method != http.MethodPost {
			continue
		}
		creates++
		require.NotContains(t, string(request.Body), "region")
		require.Empty(t, request.Header.Get("X-Daytona-Region"))
	}
	require.Equal(t, 2, creates)
}
