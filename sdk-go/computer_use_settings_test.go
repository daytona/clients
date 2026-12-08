// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// desktopGuest answers the lifecycle routes and serves status and display
// info from the given bodies.
func desktopGuest(t *testing.T, status, displays any) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch r.Method + " " + r.URL.Path {
		case "POST /computeruse/start":
			body = map[string]any{"message": "started", "status": map[string]any{}}
		case "POST /computeruse/restart":
			body = map[string]any{"message": "restarted", "status": "active", "desktop": "ready"}
		case "GET /computeruse/status":
			body = status
		case "GET /computeruse/display/info":
			body = displays
		default:
			t.Errorf("unexpected desktop request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		jsonHandler(t, body)(w, r)
	}
}

func desktopSettingsCall(
	verb string, opts *ComputerUseStartOptions,
) func(context.Context, *ComputerUse) (string, error) {
	return func(ctx context.Context, c *ComputerUse) (string, error) {
		if verb == "start" {
			got, err := c.Start(ctx, opts)
			if err != nil {
				return "", err
			}
			return got.Message, nil
		}
		got, err := c.Restart(ctx, opts)
		if err != nil {
			return "", err
		}
		return got.Message, nil
	}
}

func desktopPaths(requests []recordedRequest) []string {
	paths := make([]string, 0, len(requests))
	for _, request := range requests[1:] {
		paths = append(paths, request.Method+" "+request.Path)
	}
	return paths
}

var fullHD = &ComputerUseResolution{Width: 1920, Height: 1080}

func TestComputerUseStartRestart_whenSettingsAreConfirmedReadsStatusOnce(t *testing.T) {
	cases := map[string]struct {
		opts *ComputerUseStartOptions
		body string
	}{
		"resolution":  {&ComputerUseStartOptions{Resolution: fullHD}, `{"resolution":{"width":1920,"height":1080}}`},
		"environment": {&ComputerUseStartOptions{Environment: ComputerUseEnvironmentGNOME}, `{"environment":"gnome"}`},
		"both": {
			&ComputerUseStartOptions{Resolution: fullHD, Environment: ComputerUseEnvironmentGNOME},
			`{"resolution":{"width":1920,"height":1080},"environment":"gnome"}`,
		},
	}
	for _, verb := range []string{"start", "restart"} {
		for name, tc := range cases {
			t.Run(verb+" "+name, func(t *testing.T) {
				// Given a guest that runs the requested settings.
				sandbox, fake := computerUseTestSandbox(t, desktopGuest(t, map[string]any{
					"status": "active", "desktop": "ready", "environment": "gnome",
					"resolution": map[string]int{"width": 1920, "height": 1080},
				}, nil))
				// When
				message, err := desktopSettingsCall(verb, tc.opts)(t.Context(), sandbox.ComputerUse())
				// Then the call succeeds after one status read.
				require.NoError(t, err)
				require.NotEmpty(t, message)
				requests := fake.requests()
				require.Equal(t, []string{"POST /computeruse/" + verb, "GET /computeruse/status"}, desktopPaths(requests))
				require.JSONEq(t, tc.body, string(requests[1].Body))
			})
		}
	}
}

func TestComputerUseStartRestart_whenNoSettingsSendsNoBodyAndReadsNothing(t *testing.T) {
	for _, verb := range []string{"start", "restart"} {
		for name, opts := range map[string]*ComputerUseStartOptions{"nil": nil, "zero": {}} {
			t.Run(verb+" "+name, func(t *testing.T) {
				// Given
				sandbox, fake := computerUseTestSandbox(t, desktopGuest(t, nil, nil))
				// When
				_, err := desktopSettingsCall(verb, opts)(t.Context(), sandbox.ComputerUse())
				// Then
				require.NoError(t, err)
				requests := fake.requests()
				require.Equal(t, []string{"POST /computeruse/" + verb}, desktopPaths(requests))
				require.Empty(t, requests[1].Body)
			})
		}
	}
}

func TestComputerUseStartRestart_whenGuestRunsOtherSettingsReturnsUnsupportedOperation(t *testing.T) {
	noDisplays := map[string]any{"displays": []any{}}
	hdDisplay := map[string]any{"displays": []any{map[string]any{
		"id": 0, "x": 0, "y": 0, "width": 1280, "height": 720, "isActive": true,
	}}}
	cases := map[string]struct {
		opts     *ComputerUseStartOptions
		status   map[string]any
		displays any
		message  string
		paths    []string
	}{
		"environment absent": {
			&ComputerUseStartOptions{Environment: ComputerUseEnvironmentGNOME},
			map[string]any{"status": "active", "desktop": "ready"},
			nil,
			"desktop runs xfce, not the requested gnome; a guest that predates desktop settings ignores it", nil,
		},
		"environment differs": {
			&ComputerUseStartOptions{Environment: ComputerUseEnvironmentGNOME},
			map[string]any{"status": "active", "desktop": "ready", "environment": "xfce"},
			nil,
			"desktop runs xfce, not the requested gnome; a guest that predates desktop settings ignores it", nil,
		},
		"environment unknown": {
			&ComputerUseStartOptions{Environment: ComputerUseEnvironmentGNOME, Resolution: fullHD},
			map[string]any{
				"status": "active", "desktop": "ready", "environment": "future-desktop",
				"resolution": map[string]int{"width": 1920, "height": 1080},
			},
			nil,
			"desktop runs future-desktop, not the requested gnome; a guest that predates desktop settings ignores it", nil,
		},
		"resolution differs": {
			&ComputerUseStartOptions{Resolution: fullHD},
			map[string]any{"status": "active", "desktop": "ready", "resolution": map[string]int{"width": 1280, "height": 720}},
			nil, "desktop runs at 1280x720, not the requested 1920x1080; a guest that predates resolution selection ignores it", nil,
		},
		"resolution absent, display differs": {
			&ComputerUseStartOptions{Resolution: fullHD},
			map[string]any{"status": "active", "desktop": "ready"},
			hdDisplay,
			"desktop runs at 1280x720, not the requested 1920x1080; a guest that predates resolution selection ignores it",
			[]string{"GET /computeruse/display/info"},
		},
		"resolution absent, no display": {
			&ComputerUseStartOptions{Resolution: fullHD},
			map[string]any{"status": "active", "desktop": "ready"},
			noDisplays,
			"desktop runs at an unknown resolution, not the requested 1920x1080",
			[]string{"GET /computeruse/display/info"},
		},
	}
	for _, verb := range []string{"start", "restart"} {
		for name, tc := range cases {
			t.Run(verb+" "+name, func(t *testing.T) {
				// Given a guest that accepted the request but runs other settings.
				sandbox, fake := computerUseTestSandbox(t, desktopGuest(t, tc.status, tc.displays))
				// When
				_, err := desktopSettingsCall(verb, tc.opts)(t.Context(), sandbox.ComputerUse())
				// Then
				require.ErrorIs(t, err, ErrUnsupportedOperation)
				var sdkErr *Error
				require.ErrorAs(t, err, &sdkErr)
				require.Equal(t, "SDK", sdkErr.Source)
				require.Equal(t, 400, sdkErr.StatusCode)
				require.Contains(t, sdkErr.Message, tc.message)
				require.True(t, strings.HasSuffix(sdkErr.Message, "or another start or restart changed it"), sdkErr.Message)
				want := append([]string{"POST /computeruse/" + verb, "GET /computeruse/status"}, tc.paths...)
				require.Equal(t, want, desktopPaths(fake.requests()))
			})
		}
	}
}

func TestComputerUseStartRestart_whenGuestPredatesTheSettingsInStatusFallsBack(t *testing.T) {
	for _, verb := range []string{"start", "restart"} {
		t.Run(verb, func(t *testing.T) {
			// Given a guest that reports neither setting: it runs xfce, its only
			// environment, and its first display shows the size.
			sandbox, fake := computerUseTestSandbox(t, desktopGuest(t,
				map[string]any{"status": "active", "desktop": "ready"},
				map[string]any{"displays": []any{map[string]any{
					"id": 0, "x": 0, "y": 0, "width": 1920, "height": 1080, "isActive": true,
				}}},
			))
			// When
			_, err := desktopSettingsCall(verb, &ComputerUseStartOptions{
				Resolution: fullHD, Environment: ComputerUseEnvironmentXFCE,
			})(t.Context(), sandbox.ComputerUse())
			// Then
			require.NoError(t, err)
			require.Equal(t, []string{
				"POST /computeruse/" + verb, "GET /computeruse/status", "GET /computeruse/display/info",
			}, desktopPaths(fake.requests()))
		})
	}
}

func TestComputerUseStartRestart_whenGuestRefusesTheEnvironmentFieldKeepsItsError(t *testing.T) {
	for _, verb := range []string{"start", "restart"} {
		t.Run(verb, func(t *testing.T) {
			// Given a guest with resolution selection but not environment selection.
			sandbox, fake := computerUseTestSandbox(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, err := w.Write([]byte(`{"message":"unknown field","code":"UNPROCESSABLE_ENTITY","source":"DAYTONA_DAEMON"}`))
				if err != nil {
					t.Errorf("write desktop response: %v", err)
				}
			})
			// When
			_, err := desktopSettingsCall(verb, &ComputerUseStartOptions{
				Environment: ComputerUseEnvironmentGNOME,
			})(t.Context(), sandbox.ComputerUse())
			// Then its refusal is returned and nothing is read back.
			require.ErrorIs(t, err, ErrUnprocessableEntity)
			require.Equal(t, []string{"POST /computeruse/" + verb}, desktopPaths(fake.requests()))
		})
	}
}

func TestComputerUseStartRestart_whenStatusReadFailsReturnsItsError(t *testing.T) {
	// Given a guest whose status read fails after the start.
	sandbox, _ := computerUseTestSandbox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			if _, err := w.Write([]byte(`{"message":"busy","code":"ADDON_UNAVAILABLE"}`)); err != nil {
				t.Errorf("write desktop response: %v", err)
			}
			return
		}
		jsonHandler(t, map[string]any{"message": "started", "status": map[string]any{}})(w, r)
	})
	// When
	_, err := sandbox.ComputerUse().Start(t.Context(), &ComputerUseStartOptions{Resolution: fullHD})
	// Then
	require.NotErrorIs(t, err, ErrUnsupportedOperation)
	require.ErrorIs(t, err, ErrServiceUnavailable)
}

func TestComputerUseStatus_whenSettingsReportedReadsThemOutOfExtraFields(t *testing.T) {
	cases := map[string]struct {
		environment, resolution string
		want                    ComputerUseDesktopEnvironment
		raw                     string
		size                    *ComputerUseResolution
	}{
		"gnome":   {`"gnome"`, `{"width":1920,"height":1080}`, ComputerUseEnvironmentGNOME, "gnome", fullHD},
		"xfce":    {`"xfce"`, `{"width":1024,"height":768}`, ComputerUseEnvironmentXFCE, "xfce", &ComputerUseResolution{Width: 1024, Height: 768}},
		"unknown": {`"kde"`, `null`, ComputerUseEnvironmentUnknown, "kde", nil},
		"null":    {`null`, `null`, "", "", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			// Given
			sandbox, _ := computerUseTestSandbox(t, jsonHandler(t, map[string]any{
				"status": "active", "desktop": "ready", "future": 1,
				"environment": json.RawMessage(tc.environment), "resolution": json.RawMessage(tc.resolution),
			}))
			// When
			got, err := sandbox.ComputerUse().Status(t.Context())
			// Then
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Environment)
			require.Equal(t, tc.raw, got.RawEnvironment)
			require.Equal(t, tc.size, got.Resolution)
			require.Len(t, got.ExtraFields, 1)
			require.JSONEq(t, "1", string(got.ExtraFields["future"]))
		})
	}
}

func TestComputerUseStatus_whenSettingsMalformedReturnsBadRequest(t *testing.T) {
	for name, fields := range map[string]map[string]any{
		"environment not a string":  {"environment": 7},
		"resolution not an object":  {"resolution": "1920x1080"},
		"resolution width negative": {"resolution": map[string]any{"width": -1, "height": 720}},
		"resolution height missing": {"resolution": map[string]any{"width": 1280}},
		"resolution width too big":  {"resolution": map[string]any{"width": 1 << 31, "height": 720}},
	} {
		t.Run(name, func(t *testing.T) {
			body := map[string]any{"status": "active", "desktop": "ready"}
			for key, value := range fields {
				body[key] = value
			}
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			// When
			_, err = ParseComputerUseStatus(raw)
			// Then
			require.ErrorIs(t, err, ErrBadRequest)
		})
	}
}

func TestComputerUseDesktopEnvironment_whenContractChanges_detectsDrift(t *testing.T) {
	// Given the contract's environment vocabulary.
	data, err := os.ReadFile("../contract/toolbox-openapi.json")
	if errors.Is(err, os.ErrNotExist) && os.Getenv("DAYTONA_SDK_GO_REQUIRE_FIXTURES") == "" {
		t.Skip("environment drift requires the repository's contract fixture")
	}
	require.NoError(t, err)
	var contract struct {
		Components struct {
			Schemas struct {
				Environment struct {
					Enum []string `json:"enum"`
				} `json:"ComputerUseDesktopEnvironment"`
			} `json:"schemas"`
		} `json:"components"`
	}
	require.NoError(t, json.Unmarshal(data, &contract))
	// When / Then: every contract value has a constant and every constant is in the contract.
	known := []ComputerUseDesktopEnvironment{ComputerUseEnvironmentXFCE, ComputerUseEnvironmentGNOME}
	wire := make([]ComputerUseDesktopEnvironment, 0, len(contract.Components.Schemas.Environment.Enum))
	for _, value := range contract.Components.Schemas.Environment.Enum {
		wire = append(wire, ComputerUseDesktopEnvironment(value))
	}
	require.ElementsMatch(t, known, wire)
	for _, environment := range known {
		require.Equal(t, environment, desktopEnvironment(string(environment)))
	}
	require.Equal(t, ComputerUseEnvironmentUnknown, desktopEnvironment("unknown"))
}

func TestComputerUseStartRestart_whenEnvironmentUnknownRefusesBeforeAnyRequest(t *testing.T) {
	for _, verb := range []string{"start", "restart"} {
		t.Run(verb, func(t *testing.T) {
			// Given
			sandbox, fake := computerUseTestSandbox(t, desktopGuest(t, nil, nil))
			// When the output-only sentinel is passed as a selection.
			_, err := desktopSettingsCall(verb, &ComputerUseStartOptions{
				Environment: ComputerUseEnvironmentUnknown,
			})(t.Context(), sandbox.ComputerUse())
			// Then it is refused locally and nothing reaches the toolbox.
			require.ErrorIs(t, err, ErrBadRequest)
			var sdkErr *Error
			require.ErrorAs(t, err, &sdkErr)
			require.Equal(t, "SDK", sdkErr.Source)
			require.Contains(t, sdkErr.Message, "ComputerUseStartOptions.Environment")
			require.Empty(t, desktopPaths(fake.requests()))
		})
	}
}

func TestComputerUseStatus_whenSeveralSettingsMalformedReportsInPythonOrder(t *testing.T) {
	for name, tc := range map[string]struct {
		body    string
		mention string
		not     string
	}{
		"cause before environment": {
			`{"status":"active","desktop":"ready","cause":7,"environment":7}`, "", "environment",
		},
		"environment before resolution": {
			`{"status":"active","desktop":"ready","environment":7,"resolution":"1920x1080"}`, "environment", "resolution",
		},
	} {
		t.Run(name, func(t *testing.T) {
			// When
			_, err := ParseComputerUseStatus([]byte(tc.body))
			// Then the first field in the order cause, environment, resolution is named.
			require.ErrorIs(t, err, ErrBadRequest)
			require.NotContains(t, err.Error(), tc.not)
			require.Contains(t, err.Error(), tc.mention)
		})
	}
}
