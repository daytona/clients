// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func desktopDetail(desktop any) map[string]any {
	detail := sandboxFixture("sbx")
	if desktop != nil {
		detail["desktop"] = desktop
	}
	return detail
}

func TestCreate_whenDesktopIsRequested_sendsItAsGiven(t *testing.T) {
	for _, tc := range []struct {
		name    string
		image   string
		desktop *DesktopConfig
		sent    string
	}{
		{"omitted", "", nil, ""},
		{"server default", "", &DesktopConfig{}, `{}`},
		{"environment only", "img_base", &DesktopConfig{Environment: DesktopEnvironmentGNOME}, `{"environment":"gnome"}`},
		{
			"resolution only", "", &DesktopConfig{Resolution: &DesktopResolution{Width: 1024, Height: 768}},
			`{"resolution":{"width":1024,"height":768}}`,
		},
		{"both", "img_base", &DesktopConfig{
			Environment: DesktopEnvironmentXFCE, Resolution: &DesktopResolution{Width: 1280, Height: 720},
		}, `{"environment":"xfce","resolution":{"width":1280,"height":720}}`},
		// Values are the server's to decide: an unsupported one is sent as given.
		{"unsupported values", "", &DesktopConfig{
			Environment: "kde", Resolution: &DesktopResolution{Width: 800, Height: 600},
		}, `{"environment":"kde","resolution":{"width":800,"height":600}}`},
		// The computer-use types convert, as the DesktopConfig doc says.
		{"converted computer-use values", "", &DesktopConfig{
			Environment: DesktopEnvironment(ComputerUseEnvironmentGNOME),
			Resolution: func() *DesktopResolution {
				resolution := DesktopResolution(ComputerUseResolution{Width: 1920, Height: 1080})
				return &resolution
			}(),
		}, `{"environment":"gnome","resolution":{"width":1920,"height":1080}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given an accepted create.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST /sandboxes": jsonHandler(t, map[string]string{"id": "created", "status": "running"}),
			})
			client := newTestClient(t, fake.Server)
			// When a desktop is requested or omitted.
			sandbox, err := client.Create(t.Context(), tc.image, &CreateOptions{Desktop: tc.desktop, Wait: NoWait})
			// Then the request carries it unchanged, and the handle does not
			// infer it: the create response does not report it.
			require.NoError(t, err)
			var body map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(fake.requests()[0].Body, &body))
			if tc.sent == "" {
				require.NotContains(t, body, "desktop")
			} else {
				require.JSONEq(t, tc.sent, string(body["desktop"]))
			}
			require.Nil(t, sandbox.Info().Desktop)
			require.Nil(t, sandbox.ToJSON().Desktop)
		})
	}
}

func TestCreate_whenDesktopEnvironmentIsNotUTF8_refusesBeforeRequest(t *testing.T) {
	// Given a server that must not be reached.
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	client := newTestClient(t, fake.Server)
	// When the environment cannot be encoded.
	_, err := client.Create(t.Context(), "", &CreateOptions{
		Desktop: &DesktopConfig{Environment: DesktopEnvironment([]byte{0xff})}, Wait: NoWait,
	})
	// Then it is an SDK BadRequest and nothing is sent.
	require.ErrorIs(t, err, ErrBadRequest)
	require.ErrorContains(t, err, "Desktop.Environment")
	require.Empty(t, fake.requests())
}

func TestCreate_whenDesktopResolutionIsOutsideInt32_refusesBeforeRequest(t *testing.T) {
	resolutions := []DesktopResolution{{Width: -1, Height: 720}, {Width: 1280, Height: -1}}
	if above := int64(math.MaxInt32) + 1; strconv.IntSize == 64 {
		resolutions = append(resolutions, DesktopResolution{Width: int(above), Height: 720})
	}
	for _, resolution := range resolutions {
		t.Run(fmt.Sprintf("%dx%d", resolution.Width, resolution.Height), func(t *testing.T) {
			// Given a server that must not be reached.
			fake := newFakeServer(t, map[string]http.HandlerFunc{})
			client := newTestClient(t, fake.Server)
			// When an axis is outside the contract's range.
			_, err := client.Create(t.Context(), "", &CreateOptions{
				Desktop: &DesktopConfig{Resolution: &resolution}, Wait: NoWait,
			})
			// Then it is an SDK BadRequest and nothing is sent.
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "non-negative 32-bit integer")
			require.Empty(t, fake.requests())
		})
	}
}

func TestCreate_whenDesktopCreatesAreDisabled_returnsFeatureNotEnabled(t *testing.T) {
	// Given a deployment where desktop creates are not enabled.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			writeJSON(t, w, map[string]any{
				"code": "FEATURE_NOT_ENABLED", "source": "DAYTONA_API", "feature": "desktop",
				"message": "feature 'desktop' is not enabled for this organization",
			})
		},
	})
	client := newTestClient(t, fake.Server)
	// When a desktop create is sent.
	sandbox, err := client.Create(t.Context(), "", &CreateOptions{Desktop: &DesktopConfig{}, Wait: NoWait})
	// Then the refusal names the feature.
	require.Nil(t, sandbox)
	require.ErrorIs(t, err, ErrFeatureNotEnabled)
	var apiErr *Error
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, 403, apiErr.StatusCode)
	require.Equal(t, "desktop", apiErr.Details.Feature)
	require.Equal(t, "feature 'desktop' is not enabled for this organization", apiErr.Message)
}

func TestCreateFromBuild_whenDesktopIsRequested_sendsItOnlyWithTheSandboxCreate(t *testing.T) {
	// Given a ready build followed by an accepted sandbox create.
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /images":          jsonHandler(t, map[string]string{"id": "img-build"}),
		"GET /images/img-build": jsonHandler(t, buildImageFixture("ready")),
		"POST /sandboxes":       jsonHandler(t, map[string]string{"id": "sbx-built", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)
	// When building and booting with a desktop.
	_, err := client.CreateFromBuild(t.Context(), NewImageBuilder("python:3.12-slim"), &CreateFromBuildOptions{
		CreateOptions: CreateOptions{Desktop: &DesktopConfig{Environment: DesktopEnvironmentGNOME}, Wait: NoWait},
	})
	// Then only the sandbox request carries it.
	require.NoError(t, err)
	requests := fake.requests()
	var build, create map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(requests[0].Body, &build))
	require.NoError(t, json.Unmarshal(requests[len(requests)-1].Body, &create))
	require.Equal(t, "/sandboxes", requests[len(requests)-1].Path)
	require.NotContains(t, build, "desktop")
	require.JSONEq(t, `{"environment":"gnome"}`, string(create["desktop"]))
}

func TestCreateFromBuild_whenDesktopIsInvalid_refusesBeforeTheBuild(t *testing.T) {
	// Given a server that must not be reached.
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	client := newTestClient(t, fake.Server)
	// When the desktop cannot be sent.
	_, err := client.CreateFromBuild(t.Context(), NewImageBuilder("python:3.12-slim"), &CreateFromBuildOptions{
		CreateOptions: CreateOptions{Desktop: &DesktopConfig{Environment: DesktopEnvironment([]byte{0xff})}},
	})
	// Then nothing is built.
	require.ErrorIs(t, err, ErrBadRequest)
	require.Empty(t, fake.requests())
}

func TestSandboxDesktop_whenReadFromADetail(t *testing.T) {
	for _, tc := range []struct {
		name     string
		desktop  any
		expected *DesktopSettings
	}{
		{"absent", nil, nil},
		{
			"xfce",
			map[string]any{"environment": "xfce", "resolution": map[string]int{"width": 1280, "height": 720}},
			&DesktopSettings{
				Environment: DesktopEnvironmentXFCE, RawEnvironment: "xfce",
				Resolution: DesktopResolution{Width: 1280, Height: 720},
			},
		},
		{
			"gnome",
			map[string]any{"environment": "gnome", "resolution": map[string]int{"width": 1920, "height": 1080}},
			&DesktopSettings{
				Environment: DesktopEnvironmentGNOME, RawEnvironment: "gnome",
				Resolution: DesktopResolution{Width: 1920, Height: 1080},
			},
		},
		{
			"future",
			map[string]any{"environment": "future-desktop", "resolution": map[string]int{"width": 1600, "height": 900}},
			&DesktopSettings{
				Environment: DesktopEnvironmentUnknown, RawEnvironment: "future-desktop",
				Resolution: DesktopResolution{Width: 1600, Height: 900},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given a detail; search items that omit the desktop, as they may;
			// and plain list items that carry it.
			item := desktopDetail(tc.desktop)
			item["cursor"] = "c1"
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx": jsonHandler(t, desktopDetail(tc.desktop)),
				"GET /sandboxes/search": jsonHandler(t, map[string]any{
					"sandboxes": []any{sandboxFixture("sbx")}, "total": 1, "total_relation": "eq",
				}),
				"GET /sandboxes": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
			})
			client := newTestClient(t, fake.Server)
			// When a search item is refreshed, the sandbox is read by ID, and
			// listed where only the plain list is served.
			page, err := client.Search(t.Context(), nil)
			require.NoError(t, err)
			searched := page.Items[0]
			require.Nil(t, searched.Info().Desktop)
			require.NoError(t, searched.Refresh(t.Context()))
			got, err := client.Get(t.Context(), "sbx", nil)
			require.NoError(t, err)
			client.searchFallback.Store(true)
			listed, err := client.List(t.Context(), nil)
			require.NoError(t, err)
			// Then every response that reports it is read, and copies are independent.
			require.Equal(t, tc.expected, searched.Info().Desktop)
			require.Equal(t, tc.expected, got.Info().Desktop)
			require.Equal(t, tc.expected, listed.Items[0].Info().Desktop)
			if tc.expected == nil {
				require.Nil(t, got.ToJSON().Desktop)
				return
			}
			require.Equal(t, &SandboxDesktopJSON{
				Environment: tc.expected.Environment, RawEnvironment: tc.expected.RawEnvironment,
				Resolution: SandboxDesktopResolutionJSON{
					Width: tc.expected.Resolution.Width, Height: tc.expected.Resolution.Height,
				},
			}, got.ToJSON().Desktop)
			info := got.Info()
			info.Desktop.Resolution.Width = 1
			require.Equal(t, tc.expected, got.Info().Desktop)
		})
	}
}

func TestSandboxDesktop_whenTheDetailIsMalformed_refusesIt(t *testing.T) {
	for _, desktop := range []any{
		true,
		map[string]any{},
		map[string]any{"environment": "gnome"},
		map[string]any{"environment": 1, "resolution": map[string]int{"width": 1, "height": 1}},
		map[string]any{"environment": "xfce", "resolution": []int{1280, 720}},
		map[string]any{"environment": "xfce", "resolution": map[string]any{"width": "1280", "height": 720}},
		map[string]any{"environment": "xfce", "resolution": map[string]any{"width": 1280, "height": 720.5}},
		map[string]any{"environment": "xfce", "resolution": map[string]any{"width": -1, "height": 720}},
		map[string]any{"environment": "xfce", "resolution": map[string]any{"width": 2147483648, "height": 720}},
	} {
		encoded, err := json.Marshal(desktop)
		require.NoError(t, err)
		t.Run(string(encoded), func(t *testing.T) {
			// Given a detail whose desktop breaks the contract.
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx": jsonHandler(t, desktopDetail(desktop)),
			})
			client := newTestClient(t, fake.Server)
			// When it is read.
			_, getErr := client.Get(t.Context(), "sbx", nil)
			// Then it is the malformed-response error naming the field.
			require.ErrorIs(t, getErr, ErrBadRequest)
			require.ErrorContains(t, getErr, "desktop")
		})
	}
}

func TestDesktopEnvironment_whenTheContractChanges_detectsDrift(t *testing.T) {
	// Given the contract's environment enum.
	var contract struct {
		Components struct {
			Schemas struct {
				DesktopEnvironment struct {
					Enum []string `json:"enum"`
				} `json:"DesktopEnvironment"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(readRouteSibling(t, "../contract/api-openapi.json"), &contract))
	// When the SDK's known environments are listed.
	known := []string{string(DesktopEnvironmentXFCE), string(DesktopEnvironmentGNOME)}
	// Then they are the contract's, so a new value gets a constant (and a
	// known reading) before it is released.
	require.ElementsMatch(t, contract.Components.Schemas.DesktopEnvironment.Enum, known)
	for _, environment := range known {
		settings, err := parseDesktopSettings(jsonObject{
			"desktop": json.RawMessage(`{"environment":"` + environment + `","resolution":{"width":1280,"height":720}}`),
		})
		require.NoError(t, err)
		require.Equal(t, DesktopEnvironment(environment), settings.Environment)
	}
}

func TestCreate_whenDesktopEnvironmentIsBlank_refusesBeforeRequest(t *testing.T) {
	// Given a server that must not be reached.
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	client := newTestClient(t, fake.Server)
	// When the environment is whitespace only.
	_, err := client.Create(t.Context(), "", &CreateOptions{
		Desktop: &DesktopConfig{Environment: " \t"}, Wait: NoWait,
	})
	// Then it is an SDK BadRequest and nothing is sent.
	require.ErrorIs(t, err, ErrBadRequest)
	require.ErrorContains(t, err, "Desktop.Environment must not be blank")
	require.Empty(t, fake.requests())
}

func TestSandboxDesktop_whenABatchedWaitReadOmitsIt_keepsTheHandles(t *testing.T) {
	known := map[string]any{"environment": "gnome", "resolution": map[string]int{"width": 1920, "height": 1080}}
	other := map[string]any{"environment": "xfce", "resolution": map[string]int{"width": 1280, "height": 720}}
	for _, carried := range []bool{false, true} {
		t.Run(strconv.FormatBool(carried), func(t *testing.T) {
			// Given a handle that knows its desktop, and a batched wait read
			// whose item omits it, as batch-wait snapshots do (or carries one).
			starting := desktopDetail(known)
			starting["status"] = "starting"
			item := desktopDetail(nil)
			if carried {
				item = desktopDetail(other)
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/sbx":        jsonHandler(t, starting),
				"GET /sandboxes/batch-wait": jsonHandler(t, map[string]any{"sandboxes": []any{item}}),
			})
			client := newTestClient(t, fake.Server)
			sandbox, err := client.Get(t.Context(), "sbx", nil)
			require.NoError(t, err)
			// When the wait is decided by the batched read.
			require.NoError(t, sandbox.Wait(t.Context(), &WaitOptions{Timeout: 5 * time.Second}))
			// Then an omitted desktop keeps the handle's; a carried one replaces it.
			want := DesktopEnvironmentGNOME
			if carried {
				want = DesktopEnvironmentXFCE
			}
			require.NotNil(t, sandbox.Info().Desktop)
			require.Equal(t, want, sandbox.Info().Desktop.Environment)
		})
	}
}

func TestList_whenAToolboxLookupHasAnOutOfRangeDesktop_keepsTheItem(t *testing.T) {
	// Given a list item without a toolbox URL, whose detail breaks the contract.
	item := sandboxFixture("sbx")
	delete(item, "toolbox_proxy_url")
	item["cursor"] = "c1"
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/search": jsonHandler(t, map[string]any{
			"sandboxes": []any{item}, "total": 1, "total_relation": "eq",
		}),
		"GET /sandboxes/sbx": jsonHandler(t, desktopDetail(json.RawMessage(
			`{"environment":"xfce","resolution":{"width":2147483648,"height":720}}`))),
	})
	client := newTestClient(t, fake.Server)
	// When listing.
	page, err := client.List(t.Context(), nil)
	// Then the detail was read, and the page stands with the list item, as
	// for any unreadable detail.
	require.NoError(t, err)
	require.Contains(t, requestPaths(fake), "/sandboxes/sbx")
	require.Len(t, page.Items, 1)
	require.Nil(t, page.Items[0].Info().Desktop)
}

func requestPaths(fake *fakeServer) []string {
	requests := fake.requests()
	paths := make([]string, 0, len(requests))
	for _, request := range requests {
		paths = append(paths, request.Path)
	}
	return paths
}

func TestList_whenAToolboxLookupOmitsTheDesktop_keepsTheItems(t *testing.T) {
	// Given a list item that reports its desktop but no toolbox URL, and a
	// detail that omits the desktop.
	item := desktopDetail(map[string]any{"environment": "gnome", "resolution": map[string]int{"width": 1920, "height": 1080}})
	delete(item, "toolbox_proxy_url")
	item["cursor"] = "c1"
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"GET /sandboxes/search": jsonHandler(t, map[string]any{
			"sandboxes": []any{item}, "total": 1, "total_relation": "eq",
		}),
		"GET /sandboxes/sbx": jsonHandler(t, desktopDetail(nil)),
	})
	client := newTestClient(t, fake.Server)
	// When listing.
	page, err := client.List(t.Context(), nil)
	// Then the detail was read, and the handle keeps the item's desktop.
	require.NoError(t, err)
	require.Contains(t, requestPaths(fake), "/sandboxes/sbx")
	require.NotNil(t, page.Items[0].Info().Desktop)
	require.Equal(t, DesktopEnvironmentGNOME, page.Items[0].Info().Desktop.Environment)
}

func TestListAndSearch_whenAnItemCarriesAMalformedDesktop_refuseThePage(t *testing.T) {
	for _, operation := range []string{"search", "list"} {
		t.Run(operation, func(t *testing.T) {
			// Given a page item (with a toolbox URL, so no detail is read)
			// whose desktop breaks the contract.
			item := desktopDetail(map[string]any{"environment": "xfce"})
			item["cursor"] = "c1"
			page := map[string]any{"sandboxes": []any{item}, "total": 1, "total_relation": "eq"}
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"GET /sandboxes/search": jsonHandler(t, page),
				"GET /sandboxes":        jsonHandler(t, page),
			})
			client := newTestClient(t, fake.Server)
			// When the page is read.
			var err error
			if operation == "search" {
				_, err = client.Search(t.Context(), nil)
			} else {
				client.searchFallback.Store(true)
				_, err = client.List(t.Context(), nil)
			}
			// Then the page is refused, as for any malformed item.
			require.ErrorIs(t, err, ErrBadRequest)
			require.ErrorContains(t, err, "desktop")
		})
	}
}
