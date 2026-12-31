// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdkerrors "github.com/daytona/clients/sdk-go/pkg/errors"
	"github.com/daytona/clients/sdk-go/pkg/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestComputerUseServiceCreation(t *testing.T) {
	cu := NewComputerUseService(nil, nil)
	require.NotNil(t, cu)
}

func TestComputerUseLazyInit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()

	client := createTestToolboxClient(server)
	cu := NewComputerUseService(client, nil)

	assert.NotNil(t, cu.Mouse())
	assert.NotNil(t, cu.Keyboard())
	assert.NotNil(t, cu.Screenshot())
	assert.NotNil(t, cu.Display())
	assert.NotNil(t, cu.Recording())
	assert.NotNil(t, cu.Accessibility())

	assert.Same(t, cu.Mouse(), cu.Mouse())
	assert.Same(t, cu.Keyboard(), cu.Keyboard())
	assert.Same(t, cu.Screenshot(), cu.Screenshot())
	assert.Same(t, cu.Display(), cu.Display())
	assert.Same(t, cu.Recording(), cu.Recording())
	assert.Same(t, cu.Accessibility(), cu.Accessibility())
}

func TestComputerUseStart(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	cu := NewComputerUseService(client, nil)

	ctx := context.Background()
	err := cu.Start(ctx)
	assert.NoError(t, err)
}

func TestComputerUseStop(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	cu := NewComputerUseService(client, nil)

	ctx := context.Background()
	err := cu.Stop(ctx)
	assert.NoError(t, err)
}

func TestComputerUseGetStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "running"})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	cu := NewComputerUseService(client, nil)

	ctx := context.Background()
	status, err := cu.GetStatus(ctx)
	require.NoError(t, err)
	assert.Equal(t, "running", status["status"])
}

func TestMouseGetPosition(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"x": float64(100), "y": float64(200)})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	mouse := NewMouseService(client, nil)

	ctx := context.Background()
	pos, err := mouse.GetPosition(ctx)
	require.NoError(t, err)
	assert.NotNil(t, pos["x"])
	assert.NotNil(t, pos["y"])
}

func TestMouseMove(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"x": float64(500), "y": float64(300)})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	mouse := NewMouseService(client, nil)

	ctx := context.Background()
	pos, err := mouse.Move(ctx, 500, 300)
	require.NoError(t, err)
	assert.NotNil(t, pos)
}

func TestMouseClick(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"x": float64(100), "y": float64(200)})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	mouse := NewMouseService(client, nil)

	ctx := context.Background()
	pos, err := mouse.Click(ctx, 100, 200, nil, nil)
	require.NoError(t, err)
	assert.NotNil(t, pos)
}

func TestMouseClickWithOptions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"x": float64(100), "y": float64(200)})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	mouse := NewMouseService(client, nil)

	button := "right"
	doubleClick := true
	ctx := context.Background()
	pos, err := mouse.Click(ctx, 100, 200, &button, &doubleClick)
	require.NoError(t, err)
	assert.NotNil(t, pos)
}

func TestMouseDrag(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"x": float64(300), "y": float64(300)})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	mouse := NewMouseService(client, nil)

	ctx := context.Background()
	pos, err := mouse.Drag(ctx, 100, 100, 300, 300, nil)
	require.NoError(t, err)
	assert.NotNil(t, pos)
}

func TestMouseScroll(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"success": true})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	mouse := NewMouseService(client, nil)

	ctx := context.Background()
	success, err := mouse.Scroll(ctx, 500, 400, "down", nil)
	require.NoError(t, err)
	assert.True(t, success)
}

func TestMouseScrollWithAmount(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"success": true})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	mouse := NewMouseService(client, nil)

	amount := 5
	ctx := context.Background()
	success, err := mouse.Scroll(ctx, 500, 400, "up", &amount)
	require.NoError(t, err)
	assert.True(t, success)
}

func TestKeyboardType(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	kb := NewKeyboardService(client, nil)

	ctx := context.Background()
	err := kb.Type(ctx, "Hello, World!", nil)
	assert.NoError(t, err)
}

func TestKeyboardTypeWithDelay(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	kb := NewKeyboardService(client, nil)

	delay := 50
	ctx := context.Background()
	err := kb.Type(ctx, "slow", &delay)
	assert.NoError(t, err)
}

func TestKeyboardPress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	kb := NewKeyboardService(client, nil)

	ctx := context.Background()
	err := kb.Press(ctx, "Enter", nil)
	assert.NoError(t, err)
}

func TestKeyboardPressWithModifiers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	kb := NewKeyboardService(client, nil)

	ctx := context.Background()
	err := kb.Press(ctx, "s", []string{"ctrl"})
	assert.NoError(t, err)
}

func TestKeyboardHotkey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	kb := NewKeyboardService(client, nil)

	ctx := context.Background()
	err := kb.Hotkey(ctx, "ctrl+c")
	assert.NoError(t, err)
}

func TestDisplayGetInfo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"displays": []map[string]interface{}{
				{"width": 1920, "height": 1080},
			},
		})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	display := NewDisplayService(client, nil)

	ctx := context.Background()
	info, err := display.GetInfo(ctx)
	require.NoError(t, err)
	assert.NotNil(t, info["displays"])
}

func TestDisplayGetWindowsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "desktop not running"})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	display := NewDisplayService(client, nil)

	ctx := context.Background()
	_, err := display.GetWindows(ctx)
	require.Error(t, err)
}

func TestConvertInt32PtrToIntPtr(t *testing.T) {
	t.Run("nil input", func(t *testing.T) {
		assert.Nil(t, convertInt32PtrToIntPtr(nil))
	})

	t.Run("non-nil input", func(t *testing.T) {
		val := int32(42)
		result := convertInt32PtrToIntPtr(&val)
		require.NotNil(t, result)
		assert.Equal(t, 42, *result)
	})
}

func TestComputerUseErrorHandling(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "desktop not running"})
	}))
	defer server.Close()

	client := createTestToolboxClient(server)
	cu := NewComputerUseService(client, nil)

	ctx := context.Background()
	err := cu.Start(ctx)
	require.Error(t, err)
}

func TestScreenshotAndDisplayServices(t *testing.T) {
	t.Run("full screen and region screenshots map response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.Contains(r.URL.Path, "region") {
				writeJSONResponse(t, w, http.StatusOK, map[string]any{"screenshot": "region-image", "sizeBytes": 9})
				return
			}
			writeJSONResponse(t, w, http.StatusOK, map[string]any{"screenshot": "full-image", "sizeBytes": 12})
		}))
		defer server.Close()

		ss := NewScreenshotService(createTestToolboxClient(server), nil)
		full, err := ss.TakeFullScreen(context.Background(), boolPtr(true))
		require.NoError(t, err)
		assert.Equal(t, "full-image", full.Image)
		require.NotNil(t, full.SizeBytes)
		region, err := ss.TakeRegion(context.Background(), types.ScreenshotRegion{X: 1, Y: 2, Width: 3, Height: 4}, nil)
		require.NoError(t, err)
		assert.Equal(t, 3, region.Width)
		assert.Equal(t, "region-image", region.Image)
	})

	t.Run("display windows success", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSONResponse(t, w, http.StatusOK, map[string]any{"windows": []map[string]any{{"title": "Editor"}}})
		}))
		defer server.Close()

		display := NewDisplayService(createTestToolboxClient(server), nil)
		windows, err := display.GetWindows(context.Background())
		require.NoError(t, err)
		assert.NotEmpty(t, windows["windows"])
	})
}

func TestRecordingServiceOperations(t *testing.T) {
	assertNoTempLeak := isolateTempDir(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/download"):
			_, _ = w.Write([]byte("video-data"))
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusOK)
		default:
			writeJSONResponse(t, w, http.StatusOK, map[string]any{"id": "rec-1", "fileName": "video.mp4", "status": "completed", "filePath": "/tmp/video.mp4", "startTime": "2025-01-01T00:00:00Z"})
		}
	}))
	defer server.Close()

	recording := NewRecordingService(createTestToolboxClient(server))
	ctx := context.Background()
	localPath := filepath.Join(t.TempDir(), "nested", "video.mp4")
	require.NoError(t, recording.Download(ctx, "rec-1", localPath))
	data, err := os.ReadFile(localPath)
	require.NoError(t, err)
	assert.Equal(t, "video-data", string(data))
	require.NoError(t, recording.Delete(ctx, "rec-1"))
	assertNoTempLeak()
}

func TestRecordingServiceStartCaptureFailureIsAConflictWithItsCode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/computeruse/recordings/start", r.URL.Path)
		writeJSONResponse(t, w, http.StatusConflict, map[string]any{
			"statusCode": http.StatusConflict,
			"message":    "screen capture failed to start: ffmpeg exited with code 251",
			"code":       "RECORDING_CAPTURE_FAILED",
			"source":     sdkerrors.SourceDaemon,
		})
	}))
	defer server.Close()

	_, err := NewRecordingService(createTestToolboxClient(server)).Start(context.Background(), nil)
	require.Error(t, err)
	assert.True(t, stderrors.Is(err, sdkerrors.ErrConflict))
	var de *sdkerrors.DaytonaError
	require.True(t, stderrors.As(err, &de))
	assert.Equal(t, http.StatusConflict, de.StatusCode)
	assert.Equal(t, "RECORDING_CAPTURE_FAILED", de.Code)
	assert.Contains(t, de.Message, "ffmpeg exited with code 251")
}

func TestRecordingServiceStopReturnsAFailedRecording(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/computeruse/recordings/stop", r.URL.Path)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{
			"id": "rec-1", "fileName": "rec-1_demo.mp4", "filePath": "/tmp/rec-1_demo.mp4",
			"startTime": "2026-11-08T17:00:00Z", "endTime": "2026-11-08T17:00:05Z", "status": "failed",
		})
	}))
	defer server.Close()

	result, err := NewRecordingService(createTestToolboxClient(server)).Stop(context.Background(), "rec-1")
	require.NoError(t, err)
	assert.Equal(t, "failed", result.GetStatus())
}

func newAccessibilityTestService(t *testing.T, handler http.HandlerFunc) (*AccessibilityService, func()) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}))
	return NewAccessibilityService(createTestToolboxClient(server), nil), server.Close
}

func readJSONBody(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var body map[string]any
	require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
	return body
}

func TestAccessibilityServiceGetTree(t *testing.T) {
	var requests int
	accessibility, cleanup := newAccessibilityTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/computeruse/a11y/tree", r.URL.Path)

		requests++
		if requests == 1 {
			assert.Empty(t, r.URL.RawQuery)
		} else {
			assert.Equal(t, "pid", r.URL.Query().Get("scope"))
			assert.Equal(t, "123", r.URL.Query().Get("pid"))
			assert.Equal(t, "0", r.URL.Query().Get("maxDepth"))
		}
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"root": map[string]any{"id": "root"}})
	})
	defer cleanup()

	ctx := context.Background()

	tree, err := accessibility.GetTree(ctx, nil)
	require.NoError(t, err)
	root := tree.GetRoot()
	assert.Equal(t, "root", root.GetId())

	scope := "pid"
	pid := 123
	maxDepth := 0
	tree, err = accessibility.GetTree(ctx, &AccessibilityTreeOptions{Scope: &scope, PID: &pid, MaxDepth: &maxDepth})
	require.NoError(t, err)
	root = tree.GetRoot()
	assert.Equal(t, "root", root.GetId())
	assert.Equal(t, 2, requests)
}

func TestAccessibilityServiceFindNodes(t *testing.T) {
	var requests int
	accessibility, cleanup := newAccessibilityTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/computeruse/a11y/find", r.URL.Path)

		requests++
		body := readJSONBody(t, r)
		if requests == 1 {
			assert.Empty(t, body)
		} else {
			assert.Equal(t, "all", body["scope"])
			assert.Equal(t, "button", body["role"])
			assert.Equal(t, "Submit", body["name"])
			assert.Equal(t, "exact", body["nameMatch"])
			assert.Equal(t, float64(0), body["limit"])
			assert.Equal(t, []any{"visible"}, body["states"])
		}
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"matches": []map[string]any{{"id": "node-1"}}})
	})
	defer cleanup()

	ctx := context.Background()

	nodes, err := accessibility.FindNodes(ctx, nil)
	require.NoError(t, err)
	require.Len(t, nodes.GetMatches(), 1)
	assert.Equal(t, "node-1", nodes.GetMatches()[0].GetId())

	scope := "all"
	role := "button"
	name := "Submit"
	nameMatch := "exact"
	limit := 0
	nodes, err = accessibility.FindNodes(ctx, &AccessibilityFindOptions{
		Scope:     &scope,
		Role:      &role,
		Name:      &name,
		NameMatch: &nameMatch,
		States:    []string{"visible"},
		Limit:     &limit,
	})
	require.NoError(t, err)
	require.Len(t, nodes.GetMatches(), 1)
	assert.Equal(t, "node-1", nodes.GetMatches()[0].GetId())
	assert.Equal(t, 2, requests)
}

func TestAccessibilityServiceNodeActions(t *testing.T) {
	var requests int
	accessibility, cleanup := newAccessibilityTestService(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/computeruse/a11y/node/focus":
			body := readJSONBody(t, r)
			assert.Equal(t, "node-1", body["id"])
		case r.Method == http.MethodPost && r.URL.Path == "/computeruse/a11y/node/invoke":
			body := readJSONBody(t, r)
			assert.Equal(t, "node-2", body["id"])
			assert.Equal(t, "click", body["action"])
		case r.Method == http.MethodPost && r.URL.Path == "/computeruse/a11y/node/value":
			body := readJSONBody(t, r)
			assert.Equal(t, "node-3", body["id"])
			assert.Equal(t, "hello", body["value"])
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.String())
		}
		writeJSONResponse(t, w, http.StatusOK, map[string]any{})
	})
	defer cleanup()

	action := "click"
	ctx := context.Background()

	require.NoError(t, accessibility.FocusNode(ctx, "node-1"))
	require.NoError(t, accessibility.InvokeNode(ctx, "node-2", &action))
	require.NoError(t, accessibility.SetNodeValue(ctx, "node-3", "hello"))
	assert.Equal(t, 3, requests)
}

func newMouseTestService(t *testing.T, handler http.HandlerFunc) (*MouseService, func()) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}))
	return NewMouseService(createTestToolboxClient(server), nil), server.Close
}

func newKeyboardTestService(t *testing.T, handler http.HandlerFunc) (*KeyboardService, func()) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(w, r)
	}))
	return NewKeyboardService(createTestToolboxClient(server), nil), server.Close
}

// readRawJSONBody returns both the exact bytes the SDK put on the wire and the
// decoded body, so a test can assert on literal JSON as well as parsed values.
func readRawJSONBody(t *testing.T, r *http.Request) (string, map[string]any) {
	t.Helper()
	raw, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	var body map[string]any
	require.NoError(t, json.Unmarshal(raw, &body))
	return string(raw), body
}

func TestMouseDown(t *testing.T) {
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/computeruse/mouse/down", r.URL.Path)

		body := readJSONBody(t, r)
		assert.Equal(t, "right", body["button"])
		assert.Equal(t, float64(100), body["x"])
		assert.Equal(t, float64(200), body["y"])

		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 100, "y": 200})
	})
	defer cleanup()

	button := "right"
	x, y := 100, 200
	ctx := context.Background()

	pos, err := mouse.Down(ctx, &button, &x, &y)
	require.NoError(t, err)
	assert.Equal(t, int32(100), pos["x"])
	assert.Equal(t, int32(200), pos["y"])
}

func TestMouseUp(t *testing.T) {
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/computeruse/mouse/up", r.URL.Path)

		body := readJSONBody(t, r)
		assert.Equal(t, "middle", body["button"])
		assert.Equal(t, float64(300), body["x"])
		assert.Equal(t, float64(400), body["y"])

		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 300, "y": 400})
	})
	defer cleanup()

	button := "middle"
	x, y := 300, 400
	ctx := context.Background()

	pos, err := mouse.Up(ctx, &button, &x, &y)
	require.NoError(t, err)
	assert.Equal(t, int32(300), pos["x"])
	assert.Equal(t, int32(400), pos["y"])
}

// TestMouseDownExplicitZeroCoordinatesAreSent guards the top-left corner of the
// screen. (0, 0) is a legitimate target, but it is also Go's zero value for an
// int, so a value-typed or `omitempty`-tagged field would silently drop it and
// the press would land at the current cursor position instead. This asserts on
// the literal bytes of the outgoing request to catch that regression.
func TestMouseDownExplicitZeroCoordinatesAreSent(t *testing.T) {
	var raw string
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/computeruse/mouse/down", r.URL.Path)
		raw, body = readRawJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 0, "y": 0})
	})
	defer cleanup()

	x, y := 0, 0
	ctx := context.Background()

	pos, err := mouse.Down(ctx, nil, &x, &y)
	require.NoError(t, err)

	assert.Contains(t, raw, `"x":0`)
	assert.Contains(t, raw, `"y":0`)

	xValue, hasX := body["x"]
	require.True(t, hasX, "x must be present in the request body, got %s", raw)
	assert.Equal(t, float64(0), xValue)

	yValue, hasY := body["y"]
	require.True(t, hasY, "y must be present in the request body, got %s", raw)
	assert.Equal(t, float64(0), yValue)

	assert.Equal(t, int32(0), pos["x"])
	assert.Equal(t, int32(0), pos["y"])
}

// TestMouseDownOmitsUnsetCoordinates is the counterpart to the (0, 0) test: an
// omitted coordinate must stay off the wire so the daemon presses at the
// current cursor position rather than at the origin.
func TestMouseDownOmitsUnsetCoordinates(t *testing.T) {
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		body = readJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 10, "y": 20})
	})
	defer cleanup()

	ctx := context.Background()

	_, err := mouse.Down(ctx, nil, nil, nil)
	require.NoError(t, err)

	assert.Empty(t, body)
	assert.NotContains(t, body, "x")
	assert.NotContains(t, body, "y")
	assert.NotContains(t, body, "button")
}

func TestMouseUpOmitsUnsetCoordinates(t *testing.T) {
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/computeruse/mouse/up", r.URL.Path)
		body = readJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 10, "y": 20})
	})
	defer cleanup()

	ctx := context.Background()

	_, err := mouse.Up(ctx, nil, nil, nil)
	require.NoError(t, err)
	assert.Empty(t, body)
}

func TestKeyboardKeyDown(t *testing.T) {
	kb, cleanup := newKeyboardTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/computeruse/keyboard/down", r.URL.Path)

		body := readJSONBody(t, r)
		assert.Equal(t, "shift", body["key"])

		writeJSONResponse(t, w, http.StatusOK, map[string]any{})
	})
	defer cleanup()

	ctx := context.Background()
	assert.NoError(t, kb.KeyDown(ctx, "shift"))
}

func TestKeyboardKeyUp(t *testing.T) {
	kb, cleanup := newKeyboardTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/computeruse/keyboard/up", r.URL.Path)

		body := readJSONBody(t, r)
		assert.Equal(t, "shift", body["key"])

		writeJSONResponse(t, w, http.StatusOK, map[string]any{})
	})
	defer cleanup()

	ctx := context.Background()
	assert.NoError(t, kb.KeyUp(ctx, "shift"))
}

func TestKeyboardKeyDownAndKeyUpRoundTrip(t *testing.T) {
	var paths []string
	kb, cleanup := newKeyboardTestService(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		body := readJSONBody(t, r)
		assert.Equal(t, "ctrl", body["key"])
		writeJSONResponse(t, w, http.StatusOK, map[string]any{})
	})
	defer cleanup()

	ctx := context.Background()
	require.NoError(t, kb.KeyDown(ctx, "ctrl"))
	require.NoError(t, kb.KeyUp(ctx, "ctrl"))

	assert.Equal(t, []string{"/computeruse/keyboard/down", "/computeruse/keyboard/up"}, paths)
}

func TestMouseClickWithClicksAndModifiers(t *testing.T) {
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/computeruse/mouse/click", r.URL.Path)
		body = readJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 100, "y": 200})
	})
	defer cleanup()

	ctx := context.Background()
	pos, err := mouse.Click(ctx, 100, 200, nil, nil, WithClicks(3), WithClickModifiers("ctrl", "shift"))
	require.NoError(t, err)
	assert.NotNil(t, pos)

	assert.Equal(t, float64(100), body["x"])
	assert.Equal(t, float64(200), body["y"])
	assert.Equal(t, float64(3), body["clicks"])
	assert.Equal(t, []any{"ctrl", "shift"}, body["modifiers"])
}

// TestMouseClickExplicitZeroClicksIsSent mirrors the daemon contract, where
// `clicks` is a pointer precisely so an explicit 0 can be rejected instead of
// being silently defaulted to 1.
func TestMouseClickExplicitZeroClicksIsSent(t *testing.T) {
	var raw string
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		raw, body = readRawJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 1, "y": 1})
	})
	defer cleanup()

	ctx := context.Background()
	_, err := mouse.Click(ctx, 1, 1, nil, nil, WithClicks(0))
	require.NoError(t, err)

	assert.Contains(t, raw, `"clicks":0`)
	clicks, hasClicks := body["clicks"]
	require.True(t, hasClicks, "clicks must be present in the request body, got %s", raw)
	assert.Equal(t, float64(0), clicks)
}

func TestMouseClickOmitsUnsetOptions(t *testing.T) {
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		body = readJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 100, "y": 200})
	})
	defer cleanup()

	ctx := context.Background()
	_, err := mouse.Click(ctx, 100, 200, nil, nil)
	require.NoError(t, err)

	assert.NotContains(t, body, "clicks")
	assert.NotContains(t, body, "modifiers")
	assert.Equal(t, float64(100), body["x"])
	assert.Equal(t, float64(200), body["y"])
}

func TestMouseDragWithModifiers(t *testing.T) {
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/computeruse/mouse/drag", r.URL.Path)
		body = readJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 300, "y": 300})
	})
	defer cleanup()

	ctx := context.Background()
	pos, err := mouse.Drag(ctx, 100, 100, 300, 300, nil, WithDragModifiers("shift"))
	require.NoError(t, err)
	assert.NotNil(t, pos)

	assert.Equal(t, float64(100), body["startX"])
	assert.Equal(t, float64(100), body["startY"])
	assert.Equal(t, float64(300), body["endX"])
	assert.Equal(t, float64(300), body["endY"])
	assert.Equal(t, []any{"shift"}, body["modifiers"])
}

func TestMouseDragOmitsUnsetModifiers(t *testing.T) {
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		body = readJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"x": 300, "y": 300})
	})
	defer cleanup()

	ctx := context.Background()
	_, err := mouse.Drag(ctx, 100, 100, 300, 300, nil)
	require.NoError(t, err)
	assert.NotContains(t, body, "modifiers")
}

func TestMouseScrollWithModifiers(t *testing.T) {
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/computeruse/mouse/scroll", r.URL.Path)
		body = readJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"success": true})
	})
	defer cleanup()

	ctx := context.Background()
	success, err := mouse.Scroll(ctx, 500, 400, "right", nil, WithScrollModifiers("shift"))
	require.NoError(t, err)
	assert.True(t, success)

	assert.Equal(t, float64(500), body["x"])
	assert.Equal(t, float64(400), body["y"])
	assert.Equal(t, "right", body["direction"])
	assert.Equal(t, []any{"shift"}, body["modifiers"])
}

func TestMouseScrollOmitsUnsetModifiers(t *testing.T) {
	var body map[string]any
	mouse, cleanup := newMouseTestService(t, func(w http.ResponseWriter, r *http.Request) {
		body = readJSONBody(t, r)
		writeJSONResponse(t, w, http.StatusOK, map[string]any{"success": true})
	})
	defer cleanup()

	ctx := context.Background()
	_, err := mouse.Scroll(ctx, 500, 400, "down", nil)
	require.NoError(t, err)
	assert.NotContains(t, body, "modifiers")
}
