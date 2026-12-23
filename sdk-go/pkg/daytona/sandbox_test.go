// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	apiclient "github.com/daytona/clients/api-client-go"
	"github.com/daytona/clients/sdk-go/pkg/common"
	"github.com/daytona/clients/sdk-go/pkg/errors"
	"github.com/daytona/clients/sdk-go/pkg/options"
	"github.com/daytona/clients/sdk-go/pkg/types"
	toolbox "github.com/daytona/clients/toolbox-api-client-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNewSandboxConstruction(t *testing.T) {
	tests := []struct {
		name                string
		id                  string
		sandboxName         string
		state               apiclient.SandboxState
		target              string
		autoArchiveInterval int
		autoDeleteInterval  int
		networkBlockAll     bool
		networkAllowList    *string
	}{
		{
			name:                "basic construction",
			id:                  "test-id",
			sandboxName:         "test-name",
			state:               apiclient.SANDBOXSTATE_STARTED,
			target:              "us-east-1",
			autoArchiveInterval: 60,
			autoDeleteInterval:  -1,
			networkBlockAll:     false,
			networkAllowList:    nil,
		},
		{
			name:                "with network allow list",
			id:                  "id-2",
			sandboxName:         "sandbox-2",
			state:               apiclient.SANDBOXSTATE_STOPPED,
			target:              "eu-west-1",
			autoArchiveInterval: 0,
			autoDeleteInterval:  0,
			networkBlockAll:     true,
			networkAllowList:    strPtr("10.0.0.0/8"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			os.Clearenv()
			os.Setenv("DAYTONA_API_KEY", "test-api-key")

			client, err := NewClient()
			require.NoError(t, err)

			sandbox := newSandboxForTest(
				client,
				tt.id,
				tt.sandboxName,
				tt.state,
				tt.target,
				tt.autoArchiveInterval,
				tt.autoDeleteInterval,
				tt.networkBlockAll,
				tt.networkAllowList,
			)

			require.NotNil(t, sandbox)
			assert.Equal(t, tt.id, sandbox.ID)
			assert.Equal(t, tt.sandboxName, sandbox.Name)
			assert.Equal(t, tt.state, sandbox.State)
			assert.Equal(t, tt.target, sandbox.Target)
			assert.Equal(t, tt.autoArchiveInterval, sandbox.AutoArchiveInterval)
			assert.Equal(t, tt.autoDeleteInterval, sandbox.AutoDeleteInterval)
			require.NotNil(t, sandbox.NetworkBlockAll)
			assert.Equal(t, tt.networkBlockAll, *sandbox.NetworkBlockAll)
			require.NotNil(t, sandbox.Kvm)
			assert.False(t, *sandbox.Kvm)
			assert.Equal(t, tt.networkAllowList, sandbox.NetworkAllowList)

			assert.NotNil(t, sandbox.FileSystem)
			assert.NotNil(t, sandbox.Git)
			assert.NotNil(t, sandbox.Process)
			assert.NotNil(t, sandbox.CodeInterpreter)
			assert.NotNil(t, sandbox.ComputerUse)

			require.NotNil(t, sandbox.SandboxClass)
			assert.Equal(t, apiclient.SANDBOXCLASS_LINUX_VM, *sandbox.SandboxClass)
			require.NotNil(t, sandbox.WarmPoolId)
			assert.Equal(t, "wp-abc", *sandbox.WarmPoolId)
			require.NotNil(t, sandbox.GpuType)
			assert.Equal(t, apiclient.GPUTYPE_H100, *sandbox.GpuType)
			require.NotNil(t, sandbox.DesiredState)
			assert.Equal(t, apiclient.SANDBOXDESIREDSTATE_STARTED, *sandbox.DesiredState)
			require.NotNil(t, sandbox.DaemonVersion)
			assert.Equal(t, "0.42.0", *sandbox.DaemonVersion)
			require.NotNil(t, sandbox.OtelEndpointOverride)
			assert.Equal(t, "http://otel.test:4318", *sandbox.OtelEndpointOverride)
		})
	}
	os.Clearenv()
}

func TestSandboxKvmHydration(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	state := apiclient.SANDBOXSTATE_STARTED
	dto := &apiclient.Sandbox{
		Id:    "kvm-sandbox",
		Name:  "kvm-test",
		State: &state,
		Kvm:   true,
	}
	sandbox := NewSandbox(client, nil, dto, types.CodeLanguagePython, common.NewEventSubscriptionManager(nil))
	require.NotNil(t, sandbox.Kvm)
	assert.True(t, *sandbox.Kvm)

	os.Clearenv()
}

func TestSandboxKvmAbsentFromDTO(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	state := apiclient.SANDBOXSTATE_STARTED
	dto := &apiclient.SandboxListItem{
		Id:    "no-kvm-sandbox",
		Name:  "no-kvm-test",
		State: &state,
	}
	sandbox := NewSandbox(client, nil, dto, types.CodeLanguagePython, common.NewEventSubscriptionManager(nil))
	assert.Nil(t, sandbox.Kvm)

	os.Clearenv()
}

func TestSandboxQueueTimeoutHydration(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	state := apiclient.SANDBOXSTATE_STARTED
	queueTimedOutAt := "2026-09-29T10:00:00.000Z"
	dto := &apiclient.Sandbox{
		Id:              "queue-timeout-sandbox",
		Name:            "queue-timeout-test",
		State:           &state,
		QueueTimedOutAt: &queueTimedOutAt,
	}
	dto.SetQueueTimeout(11)

	sandbox := NewSandbox(client, nil, dto, types.CodeLanguagePython, common.NewEventSubscriptionManager(nil))
	require.NotNil(t, sandbox.QueueTimeout)
	assert.Equal(t, 11, *sandbox.QueueTimeout)
	require.NotNil(t, sandbox.QueueTimedOutAt)
	assert.Equal(t, queueTimedOutAt, *sandbox.QueueTimedOutAt)

	os.Clearenv()
}

func TestSandboxQueueTimeoutNullMapsToNil(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	state := apiclient.SANDBOXSTATE_STARTED
	dto := &apiclient.Sandbox{
		Id:    "queue-timeout-null-sandbox",
		Name:  "queue-timeout-null-test",
		State: &state,
	}
	dto.SetQueueTimeoutNil()

	sandbox := NewSandbox(client, nil, dto, types.CodeLanguagePython, common.NewEventSubscriptionManager(nil))
	assert.Nil(t, sandbox.QueueTimeout)
	assert.Nil(t, sandbox.QueueTimedOutAt)

	os.Clearenv()
}

func TestSandboxStartTimeoutValidation(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STOPPED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doStartWithTimeout(ctx, -1*time.Second)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Timeout must be a non-negative number")

	os.Clearenv()
}

func TestSandboxStopTimeoutValidation(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doStopWithTimeout(ctx, -1*time.Second, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Timeout must be a non-negative number")

	os.Clearenv()
}

func TestSandboxDeleteTimeoutValidation(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STOPPED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doDeleteWithTimeout(ctx, -1*time.Second)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Timeout must be a non-negative number")

	os.Clearenv()
}

func TestSandboxWaitForStartTimeoutValidation(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_CREATING, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doWaitForStart(ctx, -1*time.Second)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Timeout must be a non-negative number")

	os.Clearenv()
}

func TestSandboxWaitForStopTimeoutValidation(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STOPPING, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doWaitForStop(ctx, -1*time.Second, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Timeout must be a non-negative number")

	os.Clearenv()
}

func TestSandboxSetAutoArchiveIntervalNil(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doSetAutoArchiveInterval(ctx, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "intervalMinutes cannot be nil")

	os.Clearenv()
}

func TestSandboxSetAutoDeleteIntervalNil(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doSetAutoDeleteInterval(ctx, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "intervalMinutes cannot be nil")

	os.Clearenv()
}

func TestSandboxResizeNilResources(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doResizeWithTimeout(ctx, nil, 60*time.Second)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Resources must not be nil")

	os.Clearenv()
}

func TestSandboxResizeTimeoutValidation(t *testing.T) {
	os.Clearenv()
	os.Setenv("DAYTONA_API_KEY", "test-api-key")

	client, err := NewClient()
	require.NoError(t, err)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err = sandbox.doResizeWithTimeout(ctx, &types.Resources{CPU: 2}, -1*time.Second)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Timeout must be a non-negative number")

	os.Clearenv()
}

func TestSandboxSetPublic(t *testing.T) {
	requests := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.Path
		payload := testSandboxPayload("test-id", "test", apiclient.SANDBOXSTATE_STARTED)
		payload["public"] = true
		writeJSONResponse(t, w, http.StatusOK, payload)
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	require.NoError(t, sandbox.doSetPublic(context.Background(), true))
	assert.Equal(t, "POST /sandbox/test-id/public/true", <-requests)
	assert.True(t, sandbox.Public)

	os.Clearenv()
}

func TestSandboxSetPublicAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusForbidden, map[string]string{"message": "forbidden"})
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	require.Error(t, sandbox.doSetPublic(context.Background(), true))
	assert.False(t, sandbox.Public)

	os.Clearenv()
}

func TestSandboxStartAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "start failed"})
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STOPPED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err := sandbox.doStartWithTimeout(ctx, 5*time.Second)
	require.Error(t, err)

	os.Clearenv()
}

func TestSandboxStopAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "stop failed"})
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err := sandbox.doStopWithTimeout(ctx, 5*time.Second, false)
	require.Error(t, err)

	os.Clearenv()
}

func TestSandboxDeleteAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "forbidden"})
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STOPPED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err := sandbox.doDeleteWithTimeout(ctx, 5*time.Second)
	require.Error(t, err)

	os.Clearenv()
}

func TestSandboxSetLabelsAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "server error"})
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err := sandbox.doSetLabels(ctx, map[string]string{"env": "dev"})
	require.Error(t, err)

	os.Clearenv()
}

func TestSandboxArchiveAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "archive failed"})
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STOPPED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err := sandbox.doArchive(ctx)
	require.Error(t, err)

	os.Clearenv()
}

func newSandboxForTest(client *Client, id string, sandboxName string, state apiclient.SandboxState, target string, autoArchiveInterval int, autoDeleteInterval int, networkBlockAll bool, networkAllowList *string) *Sandbox {
	archive := float32(autoArchiveInterval)
	del := float32(autoDeleteInterval)
	sandboxClass := "linux-vm"
	warmPoolId := "wp-abc"
	gpuType := apiclient.GPUTYPE_H100
	desiredState := apiclient.SANDBOXDESIREDSTATE_STARTED
	daemonVersion := "0.42.0"
	otelOverride := "http://otel.test:4318"
	dto := &apiclient.Sandbox{
		Id:                   id,
		Name:                 sandboxName,
		Target:               target,
		State:                &state,
		NetworkBlockAll:      networkBlockAll,
		NetworkAllowList:     networkAllowList,
		AutoArchiveInterval:  &archive,
		AutoDeleteInterval:   &del,
		SandboxClass:         &sandboxClass,
		WarmPoolId:           &warmPoolId,
		GpuType:              &gpuType,
		DesiredState:         &desiredState,
		DaemonVersion:        &daemonVersion,
		OtelEndpointOverride: &otelOverride,
	}
	return NewSandbox(client, nil, dto, types.CodeLanguagePython, common.NewEventSubscriptionManager(nil))
}

// newSandboxForToolboxTest builds a minimal Sandbox connected to a real toolbox
// HTTP server for tests that exercise toolbox-API methods.
func newSandboxForToolboxTest(toolboxClient *toolbox.APIClient, id string, state apiclient.SandboxState) *Sandbox {
	dto := &apiclient.Sandbox{
		Id:    id,
		Name:  "name",
		State: &state,
	}
	return NewSandbox(nil, toolboxClient, dto, types.CodeLanguagePython, common.NewEventSubscriptionManager(nil))
}

func TestSandboxCreateLspServer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()

	sandbox := newSandboxForToolboxTest(createTestToolboxClient(server), "sb", apiclient.SANDBOXSTATE_STARTED)
	// Wire a non-nil otel state so we can assert it is propagated to the LSP
	// service — instrumentation that external callers cannot supply themselves
	// (otelState is unexported) is the reason this accessor exists.
	sandbox.otel = &otelState{}

	lsp := sandbox.CreateLspServer(types.LspLanguagePython, "/home/user/project")

	require.NotNil(t, lsp)
	require.Equal(t, types.LspLanguageID("python"), lsp.languageID)
	require.Equal(t, "/home/user/project", lsp.projectPath)
	require.Same(t, sandbox.ToolboxClient, lsp.toolboxClient)
	require.Same(t, sandbox.otel, lsp.otel)
}

func TestNextWaitForStatePollInterval(t *testing.T) {
	t.Run("polling stays fast for first five seconds", func(t *testing.T) {
		assert.Equal(t, waitForStatePollingInitialInterval, nextWaitForStatePollInterval(waitForStatePollingInitialInterval, 5*time.Second))
	})

	t.Run("polling backs off after five seconds", func(t *testing.T) {
		assert.Equal(t, 110*time.Millisecond, nextWaitForStatePollInterval(waitForStatePollingInitialInterval, 6*time.Second))
		assert.Equal(t, waitForStatePollingBackoffMax, nextWaitForStatePollInterval(waitForStatePollingBackoffMax, 10*time.Second))
	})

}

func stubWaitForStatePollRandom(t *testing.T, value float64) {
	t.Helper()
	original := waitForStatePollRandom
	waitForStatePollRandom = func() float64 { return value }
	t.Cleanup(func() { waitForStatePollRandom = original })
}

func TestWaitForStatePollInterval(t *testing.T) {
	tests := []struct {
		name   string
		mode   waitPollMode
		random float64
		want   time.Duration
	}{
		{"event-backed at the low jitter bound", waitPollEventBacked, 0, 4 * time.Second},
		{"event-backed without jitter", waitPollEventBacked, 0.5, 5 * time.Second},
		{"event-backed at the high jitter bound", waitPollEventBacked, 1, 6 * time.Second},
		{"subscribed but disconnected at the low jitter bound", waitPollSubscribed, 0, 800 * time.Millisecond},
		{"subscribed but disconnected without jitter", waitPollSubscribed, 0.5, time.Second},
		{"subscribed but disconnected at the high jitter bound", waitPollSubscribed, 1, 1200 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubWaitForStatePollRandom(t, tt.random)
			assert.Equal(t, tt.want, newWaitPollSchedule().next(tt.mode))
		})
	}

	t.Run("unsubscribed keeps the fast cadence without jitter", func(t *testing.T) {
		original := waitForStatePollRandom
		waitForStatePollRandom = func() float64 {
			t.Error("the fast cadence must not draw jitter")
			return 0
		}
		t.Cleanup(func() { waitForStatePollRandom = original })

		schedule := newWaitPollSchedule()
		assert.Equal(t, waitForStatePollingInitialInterval, schedule.next(waitPollUnsubscribed))
		schedule.fast = 110 * time.Millisecond
		assert.Equal(t, 110*time.Millisecond, schedule.next(waitPollUnsubscribed))
	})
}

func TestWaitPollScheduleFallbackBacksOff(t *testing.T) {
	seconds := func(values ...float64) []time.Duration {
		out := make([]time.Duration, len(values))
		for i, v := range values {
			out[i] = time.Duration(v * float64(time.Second))
		}
		return out
	}
	sequence := func(random float64, n int) []time.Duration {
		stubWaitForStatePollRandom(t, random)
		schedule := newWaitPollSchedule()
		out := make([]time.Duration, n)
		for i := range out {
			out[i] = schedule.next(waitPollSubscribed)
		}
		return out
	}
	// 1 s growing x1.5 up to 10 s, each with +-20 % jitter.
	assert.Equal(t, seconds(1, 1.5, 2.25, 3.375, 5.0625, 7.59375, 10, 10), sequence(0.5, 8))
	assert.Equal(t, seconds(0.8, 1.2, 1.8, 2.7, 4.05, 6.075, 8, 8), sequence(0, 8))
	assert.Equal(t, seconds(1.2, 1.8, 2.7, 4.05, 6.075, 9.1125, 12, 12), sequence(1, 8))

	t.Run("starts over after a stretch of being event-backed", func(t *testing.T) {
		stubWaitForStatePollRandom(t, 0.5)
		schedule := newWaitPollSchedule()
		var got []time.Duration
		for _, mode := range []waitPollMode{waitPollSubscribed, waitPollSubscribed, waitPollSubscribed, waitPollEventBacked, waitPollEventBacked, waitPollSubscribed, waitPollSubscribed} {
			got = append(got, schedule.next(mode))
		}
		assert.Equal(t, seconds(1, 1.5, 2.25, 5, 5, 1, 1.5), got)
	})
}

func TestSandboxWaitBacksOffOnGatewayErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		run     func(*Sandbox, context.Context) error
		pending apiclient.SandboxState
		target  apiclient.SandboxState
	}{
		{"start", (*Sandbox).Start, apiclient.SANDBOXSTATE_STARTING, apiclient.SANDBOXSTATE_STARTED},
		{"pause", (*Sandbox).Pause, apiclient.SANDBOXSTATE_PAUSING, apiclient.SANDBOXSTATE_PAUSED},
		{"stop", (*Sandbox).Stop, apiclient.SANDBOXSTATE_ERROR, apiclient.SANDBOXSTATE_STOPPED},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				stubWaitForStatePollRandom(t, 0.5)
				var posts int
				var delays []time.Duration
				last := time.Now()
				cfg := apiclient.NewConfiguration()
				cfg.HTTPClient = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					w := httptest.NewRecorder()
					if r.Method == http.MethodPost {
						posts++
						writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", tc.pending))
						return w.Result(), nil
					}
					delays = append(delays, time.Since(last))
					last = time.Now()
					switch len(delays) {
					case 1:
						w.Header().Set("Content-Type", "text/html")
						w.WriteHeader(http.StatusBadGateway)
						_, err := w.WriteString("<html>Bad Gateway</html>")
						require.NoError(t, err)
					case 2:
						w.Header().Set("Retry-After", "3")
						w.WriteHeader(http.StatusServiceUnavailable)
					case 3:
						w.WriteHeader(http.StatusGatewayTimeout)
					default:
						writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", tc.target))
					}
					return w.Result(), nil
				})}
				client := &Client{apiClient: apiclient.NewAPIClient(cfg)}
				sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)

				require.NoError(t, tc.run(sandbox, t.Context()))
				assert.Equal(t, tc.target, sandbox.currentState())
				assert.Equal(t, 1, posts)
				assert.Equal(t, []time.Duration{0, time.Second, 3300 * time.Millisecond, 2250 * time.Millisecond}, delays)
			})
		})
	}
}

func TestStopAppliesStopResponseWithoutRefresh(t *testing.T) {
	tests := []struct {
		name     string
		response func(t *testing.T, w http.ResponseWriter)
		wantGets int32
	}{
		{
			name: "response already stopped",
			response: func(t *testing.T, w http.ResponseWriter) {
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STOPPED))
			},
			wantGets: 0,
		},
		{
			name:     "empty response from an older server",
			response: func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusOK) },
			wantGets: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gets int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/stop") {
					tt.response(t, w)
					return
				}
				if r.Method == http.MethodGet {
					atomic.AddInt32(&gets, 1)
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STOPPED))
			}))
			defer server.Close()

			client := createTestClientWithServer(t, server)
			sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
			require.NoError(t, sandbox.doStopWithTimeout(context.Background(), 5*time.Second, false))
			assert.Equal(t, apiclient.SANDBOXSTATE_STOPPED, sandbox.currentState())
			assert.Equal(t, tt.wantGets, atomic.LoadInt32(&gets))
		})
	}
}

func TestPauseAppliesPauseResponseWithoutRefresh(t *testing.T) {
	tests := []struct {
		name     string
		response func(t *testing.T, w http.ResponseWriter)
		wantGets int32
	}{
		{
			name: "response already paused",
			response: func(t *testing.T, w http.ResponseWriter) {
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_PAUSED))
			},
			wantGets: 0,
		},
		{
			name:     "empty response from an older server",
			response: func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusOK) },
			wantGets: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gets int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pause") {
					tt.response(t, w)
					return
				}
				if r.Method == http.MethodGet {
					atomic.AddInt32(&gets, 1)
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_PAUSED))
			}))
			defer server.Close()

			client := createTestClientWithServer(t, server)
			sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
			require.NoError(t, sandbox.doPauseWithTimeout(context.Background(), 5*time.Second))
			assert.Equal(t, apiclient.SANDBOXSTATE_PAUSED, sandbox.currentState())
			assert.Equal(t, tt.wantGets, atomic.LoadInt32(&gets))
		})
	}
}

func TestSandboxRefreshDataSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload := testSandboxPayload("sb-1", "refreshed", apiclient.SANDBOXSTATE_STARTED)
		payload["target"] = "eu-west-1"
		payload["networkBlockAll"] = true
		payload["networkAllowList"] = "10.0.0.0/8"
		writeJSONResponse(t, w, http.StatusOK, payload)
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb-1", "before", apiclient.SANDBOXSTATE_CREATING, "us-east-1", 1, 2, false, nil)

	require.NoError(t, sandbox.RefreshData(context.Background()))
	assert.Equal(t, "refreshed", sandbox.Name)
	assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, sandbox.State)
	assert.Equal(t, "eu-west-1", sandbox.Target)
	require.NotNil(t, sandbox.NetworkBlockAll)
	assert.True(t, *sandbox.NetworkBlockAll)
	require.NotNil(t, sandbox.NetworkAllowList)
	assert.Equal(t, "10.0.0.0/8", *sandbox.NetworkAllowList)
	require.NotNil(t, sandbox.SandboxClass)
	assert.Equal(t, apiclient.SANDBOXCLASS_LINUX_VM, *sandbox.SandboxClass)
	require.NotNil(t, sandbox.WarmPoolId)
	assert.Equal(t, "wp-abc", *sandbox.WarmPoolId)
	require.NotNil(t, sandbox.GpuType)
	assert.Equal(t, apiclient.GPUTYPE_H100, *sandbox.GpuType)
	require.NotNil(t, sandbox.DesiredState)
	assert.Equal(t, apiclient.SANDBOXDESIREDSTATE_STARTED, *sandbox.DesiredState)
	require.NotNil(t, sandbox.DaemonVersion)
	assert.Equal(t, "0.42.0", *sandbox.DaemonVersion)
	require.NotNil(t, sandbox.OtelEndpointOverride)
	assert.Equal(t, "http://otel.test:4318", *sandbox.OtelEndpointOverride)
}

func TestSandboxRefreshDataClearsAbsentOptionalFields(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload := testSandboxPayload("sb-1", "refreshed", apiclient.SANDBOXSTATE_STARTED)
		for _, key := range []string{"sandboxClass", "warmPoolId", "gpuType", "desiredState", "daemonVersion", "otelEndpointOverride"} {
			delete(payload, key)
		}
		writeJSONResponse(t, w, http.StatusOK, payload)
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb-1", "before", apiclient.SANDBOXSTATE_CREATING, "us-east-1", 1, 2, false, nil)
	require.NotNil(t, sandbox.WarmPoolId)
	require.NotNil(t, sandbox.SandboxClass)

	require.NoError(t, sandbox.RefreshData(context.Background()))
	assert.Nil(t, sandbox.SandboxClass)
	assert.Nil(t, sandbox.WarmPoolId)
	assert.Nil(t, sandbox.GpuType)
	assert.Nil(t, sandbox.DesiredState)
	assert.Nil(t, sandbox.DaemonVersion)
	assert.Nil(t, sandbox.OtelEndpointOverride)
}

func TestSandboxInfoMethods(t *testing.T) {
	t.Run("successfully gets user home and work dir", func(t *testing.T) {
		var calls int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			switch calls {
			case 1:
				writeJSONResponse(t, w, http.StatusOK, map[string]any{"dir": "/home/daytona"})
			case 2:
				writeJSONResponse(t, w, http.StatusOK, map[string]any{"dir": "/workspace"})
			default:
				http.NotFound(w, r)
			}
		}))
		defer server.Close()

		sandbox := newSandboxForToolboxTest(createTestToolboxClient(server), "sb", apiclient.SANDBOXSTATE_STARTED)
		home, err := sandbox.GetUserHomeDir(context.Background())
		require.NoError(t, err)
		workdir, err := sandbox.GetWorkingDir(context.Background())
		require.NoError(t, err)
		assert.Equal(t, "/home/daytona", home)
		assert.Equal(t, "/workspace", workdir)
	})

	t.Run("converts toolbox errors", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writeJSONResponse(t, w, http.StatusInternalServerError, map[string]string{"message": "boom"})
		}))
		defer server.Close()

		sandbox := newSandboxForToolboxTest(createTestToolboxClient(server), "sb", apiclient.SANDBOXSTATE_STARTED)
		_, err := sandbox.GetUserHomeDir(context.Background())
		require.Error(t, err)
		_, err = sandbox.GetWorkingDir(context.Background())
		require.Error(t, err)
	})
}

func TestSandboxLifecycleSuccessPaths(t *testing.T) {
	t.Run("start stop and delete succeed", func(t *testing.T) {
		var getCount int
		var deleted bool
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost:
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STARTING))
			case http.MethodGet:
				if deleted {
					writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_DESTROYED))
					return
				}
				getCount++
				state := apiclient.SANDBOXSTATE_STARTED
				if getCount > 1 {
					state = apiclient.SANDBOXSTATE_STOPPED
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
			case http.MethodDelete:
				deleted = true
				w.WriteHeader(http.StatusOK)
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STOPPED, "us", 0, -1, false, nil)
		require.NoError(t, sandbox.doStartWithTimeout(context.Background(), 1500*time.Millisecond))
		require.NoError(t, sandbox.doStopWithTimeout(context.Background(), 1500*time.Millisecond, true))
		require.NoError(t, sandbox.doDeleteWithTimeout(context.Background(), 1500*time.Millisecond))
	})

	t.Run("wait for start returns sandbox error state", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			payload := testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_ERROR)
			payload["errorReason"] = "failed"
			writeJSONResponse(t, w, http.StatusOK, payload)
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTING, "us", 0, -1, false, nil)
		err := sandbox.doWaitForStart(context.Background(), 1500*time.Millisecond)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "sandbox entered error state: error, error reason: failed")
		var daytonaErr *errors.DaytonaError
		assert.False(t, stderrors.As(err, &daytonaErr), "error-state failures must not be wrapped in DaytonaError")
	})

	t.Run("wait for start returns queue timeout error when sandbox is destroyed by queue timeout", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			payload := testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_DESTROYED)
			payload["queueTimeout"] = 9
			payload["queueTimedOutAt"] = "2026-09-29T10:00:00.000Z"
			writeJSONResponse(t, w, http.StatusOK, payload)
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTING, "us", 0, -1, false, nil)
		err := sandbox.doWaitForStart(context.Background(), 1500*time.Millisecond)
		require.Error(t, err)
		assert.ErrorIs(t, err, errors.ErrQueueTimeout)
		assert.ErrorIs(t, err, errors.ErrTimeout)
		assert.EqualError(t, err, "Daytona error (status 408): Sandbox sb was destroyed after waiting 9 minutes for a runner (queue timed out at 2026-09-29T10:00:00.000Z)")
	})

	t.Run("wait for start returns queue timeout error immediately from cached destroyed state", func(t *testing.T) {
		server := httptest.NewServer(http.NotFoundHandler())
		defer server.Close()
		client := createTestClientWithServer(t, server)
		queueTimeout := 4
		queueTimedOutAt := "2026-09-29T10:10:00.000Z"
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_DESTROYED, "us", 0, -1, false, nil)
		sandbox.QueueTimeout = &queueTimeout
		sandbox.QueueTimedOutAt = &queueTimedOutAt

		err := sandbox.doWaitForStart(context.Background(), 1500*time.Millisecond)
		require.Error(t, err)
		assert.ErrorIs(t, err, errors.ErrQueueTimeout)
		assert.ErrorIs(t, err, errors.ErrTimeout)
	})

	t.Run("wait for start returns spot eviction error when sandbox is destroyed by spot preemption", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			payload := testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_DESTROYED)
			payload["spotEvictedAt"] = "2026-09-29T10:05:00.000Z"
			writeJSONResponse(t, w, http.StatusOK, payload)
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTING, "us", 0, -1, false, nil)
		err := sandbox.doWaitForStart(context.Background(), 1500*time.Millisecond)
		require.Error(t, err)
		assert.ErrorIs(t, err, errors.ErrSpotEvicted)
		assert.EqualError(t, err, "Daytona error: Sandbox sb was evicted by spot preemption at 2026-09-29T10:05:00.000Z")
	})
}

func TestSandboxSetLabels(t *testing.T) {
	tests := []struct {
		name     string
		response func(t *testing.T, w http.ResponseWriter)
		want     map[string]string
		wantGets int32
	}{
		{
			name: "applies the labels the replace call returns",
			response: func(t *testing.T, w http.ResponseWriter) {
				writeJSONResponse(t, w, http.StatusOK, map[string]any{"labels": map[string]string{"env": "test"}})
			},
			want:     map[string]string{"env": "test"},
			wantGets: 0,
		},
		{
			name:     "refreshes once when an older server returns no body",
			response: func(_ *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusOK) },
			want:     map[string]string{"from": "refresh"},
			wantGets: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gets int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPut:
					tt.response(t, w)
				case http.MethodGet:
					atomic.AddInt32(&gets, 1)
					payload := testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STARTED)
					payload["labels"] = map[string]string{"from": "refresh"}
					writeJSONResponse(t, w, http.StatusOK, payload)
				default:
					w.WriteHeader(http.StatusOK)
				}
			}))
			defer server.Close()

			client := createTestClientWithServer(t, server)
			sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
			require.NoError(t, sandbox.SetLabels(context.Background(), map[string]string{"env": "test"}))
			assert.Equal(t, tt.want, sandbox.Labels)
			assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, sandbox.State)
			assert.Equal(t, tt.wantGets, atomic.LoadInt32(&gets))
		})
	}
}

func TestForkWithStartedResponseRecordsWaitForStartSpan(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("forked", "forked-name", apiclient.SANDBOXSTATE_STARTED))
	}))
	defer server.Close()

	recorder := tracetest.NewSpanRecorder()
	tracerProvider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
	client := createTestClientWithServer(t, server)
	client.Otel = &otelState{
		tracer:     tracerProvider.Tracer("test"),
		meter:      metricnoop.NewMeterProvider().Meter("test"),
		histograms: map[string]metric.Float64Histogram{},
	}
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)

	forked, err := sandbox.ForkWithTimeout(context.Background(), nil, 3*time.Second)
	require.NoError(t, err)
	assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, forked.currentState())

	var names []string
	for _, span := range recorder.Ended() {
		names = append(names, span.Name())
	}
	assert.Contains(t, names, "Sandbox.WaitForStart")
}

func TestSandboxForkAndSnapshot(t *testing.T) {
	t.Run("fork succeeds and waits for start", func(t *testing.T) {
		var getCount int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost:
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("forked", "forked-name", apiclient.SANDBOXSTATE_STARTING))
			case http.MethodGet:
				getCount++
				state := apiclient.SANDBOXSTATE_STARTING
				if getCount > 1 {
					state = apiclient.SANDBOXSTATE_STARTED
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("forked", "forked-name", state))
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
		forked, err := sandbox.ForkWithTimeout(context.Background(), strPtr("forked-name"), 3*time.Second)
		require.NoError(t, err)
		assert.Equal(t, "forked", forked.ID)
	})

	t.Run("create snapshot waits until snapshotting finishes", func(t *testing.T) {
		var getCount int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost:
				var req apiclient.CreateSandboxSnapshot
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
				assert.Equal(t, "snap-name", req.Name)
				assert.False(t, req.GetIncludeMemory())
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_SNAPSHOTTING))
			case http.MethodGet:
				getCount++
				state := apiclient.SANDBOXSTATE_SNAPSHOTTING
				if getCount > 1 {
					state = apiclient.SANDBOXSTATE_STARTED
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
		require.NoError(t, sandbox.CreateSnapshotWithTimeout(context.Background(), "snap-name", 2*time.Second))
		assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, sandbox.currentState())
	})

	t.Run("create snapshot includes memory when requested", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req apiclient.CreateSandboxSnapshot
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
			assert.Equal(t, "with-memory", req.Name)
			assert.True(t, req.GetIncludeMemory())
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STARTED))
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
		require.NoError(t, sandbox.CreateSnapshot(t.Context(), "with-memory", options.WithIncludeMemory(true)))
	})
}

func TestSandboxDeprecatedAliases(t *testing.T) {
	t.Run("ExperimentalForkWithTimeout delegates to ForkWithTimeout", func(t *testing.T) {
		var getCount int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost:
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("forked", "forked-name", apiclient.SANDBOXSTATE_STARTING))
			case http.MethodGet:
				getCount++
				state := apiclient.SANDBOXSTATE_STARTING
				if getCount > 1 {
					state = apiclient.SANDBOXSTATE_STARTED
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("forked", "forked-name", state))
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
		forked, err := sandbox.ExperimentalForkWithTimeout(context.Background(), strPtr("forked-name"), 3*time.Second)
		require.NoError(t, err)
		assert.Equal(t, "forked", forked.ID)
	})

	t.Run("ExperimentalCreateSnapshotWithTimeout delegates to CreateSnapshotWithTimeout", func(t *testing.T) {
		var getCount int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost:
				w.WriteHeader(http.StatusOK)
			case http.MethodGet:
				getCount++
				state := apiclient.SANDBOXSTATE_SNAPSHOTTING
				if getCount > 1 {
					state = apiclient.SANDBOXSTATE_STARTED
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
		require.NoError(t, sandbox.ExperimentalCreateSnapshotWithTimeout(context.Background(), "snap-name", 2*time.Second))
	})

	t.Run("ExperimentalFork delegates to Fork", func(t *testing.T) {
		var getCount int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost:
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("forked", "forked-name", apiclient.SANDBOXSTATE_STARTING))
			case http.MethodGet:
				getCount++
				state := apiclient.SANDBOXSTATE_STARTING
				if getCount > 1 {
					state = apiclient.SANDBOXSTATE_STARTED
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("forked", "forked-name", state))
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
		forked, err := sandbox.ExperimentalFork(context.Background(), strPtr("forked-name"))
		require.NoError(t, err)
		assert.Equal(t, "forked", forked.ID)
	})

	t.Run("ExperimentalCreateSnapshot delegates to CreateSnapshot", func(t *testing.T) {
		var getCount int
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPost:
				w.WriteHeader(http.StatusOK)
			case http.MethodGet:
				getCount++
				state := apiclient.SANDBOXSTATE_SNAPSHOTTING
				if getCount > 1 {
					state = apiclient.SANDBOXSTATE_STARTED
				}
				writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
			default:
				w.WriteHeader(http.StatusOK)
			}
		}))
		defer server.Close()

		client := createTestClientWithServer(t, server)
		sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
		require.NoError(t, sandbox.ExperimentalCreateSnapshot(context.Background(), "snap-name"))
	})
}

func TestSandboxResizeFlow(t *testing.T) {
	var getCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			getCount++
			state := apiclient.SANDBOXSTATE_RESIZING
			if getCount > 1 {
				state = apiclient.SANDBOXSTATE_STARTED
			}
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
		default:
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_RESIZING))
		}
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
	require.NoError(t, sandbox.ResizeWithTimeout(context.Background(), &types.Resources{CPU: 2, Memory: 2048, Disk: 10}, 3*time.Second))
}

func TestSandboxUpdateSecrets(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPut, r.Method)
		assert.Contains(t, r.URL.Path, "/secrets")
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "refreshed-name", apiclient.SANDBOXSTATE_STARTED))
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STOPPED, "us", 0, -1, false, nil)

	ctx := context.Background()
	require.NoError(t, sandbox.UpdateSecrets(ctx, map[string]string{"FOO": "foo-secret"}))
	assert.Equal(t, map[string]any{"secrets": []any{map[string]any{"FOO": "foo-secret"}}}, body)
	// The sandbox is refreshed from the response DTO.
	assert.Equal(t, "refreshed-name", sandbox.Name)
	assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, sandbox.State)

	// An empty map must send an explicit empty array (detaches all secrets),
	// not omit the required field.
	require.NoError(t, sandbox.UpdateSecrets(ctx, map[string]string{}))
	assert.Equal(t, map[string]any{"secrets": []any{}}, body)

	// A nil map is rejected so an uninitialized map can't silently detach all secrets.
	require.Error(t, sandbox.UpdateSecrets(ctx, nil))
}

func TestSandboxUpdateNetworkSettingsOutboundProxyURL(t *testing.T) {
	newURL := "http://new@proxy.example.com:3128"
	var body map[string]any
	respondWith := newURL
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Contains(t, r.URL.Path, "/network-settings")
		body = nil
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		payload := testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STARTED)
		if respondWith != "" {
			payload["outboundProxyUrl"] = respondWith
		}
		writeJSONResponse(t, w, http.StatusOK, payload)
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
	ctx := context.Background()

	require.NoError(t, sandbox.UpdateNetworkSettings(ctx, apiclient.UpdateSandboxNetworkSettings{OutboundProxyUrl: apiclient.PtrString(newURL)}))
	assert.Equal(t, map[string]any{"outboundProxyUrl": newURL}, body)
	require.NotNil(t, sandbox.OutboundProxyUrl)
	assert.Equal(t, newURL, *sandbox.OutboundProxyUrl)

	// An empty string removes the proxy: it must be sent, not omitted.
	respondWith = ""
	require.NoError(t, sandbox.UpdateNetworkSettings(ctx, apiclient.UpdateSandboxNetworkSettings{OutboundProxyUrl: apiclient.PtrString("")}))
	assert.Equal(t, map[string]any{"outboundProxyUrl": ""}, body)
	assert.Nil(t, sandbox.OutboundProxyUrl)
}

func TestSandboxUpdateSecretsAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": "server error"})
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)

	sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)

	ctx := context.Background()
	err := sandbox.doUpdateSecrets(ctx, map[string]string{"FOO": "foo-secret"})
	require.Error(t, err)
}

func TestSandboxUpdateEnv(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Contains(t, r.URL.Path, "/env")
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		// The daemon responds with a status message, not the resulting environment.
		writeJSONResponse(t, w, http.StatusOK, map[string]string{"message": "Environment updated successfully"})
	}))
	defer server.Close()

	sandbox := newSandboxForToolboxTest(createTestToolboxClient(server), "sb", apiclient.SANDBOXSTATE_STARTED)

	require.NoError(t, sandbox.UpdateEnv(context.Background(), map[string]string{"FOO": "bar"}, []string{"OLD_VAR"}))

	assert.Equal(t, map[string]any{"FOO": "bar"}, body["set"])
	assert.Equal(t, []any{"OLD_VAR"}, body["unset"])
	// UnsetValuePrefix is an internal reconciliation knob and must never be sent.
	assert.NotContains(t, body, "unsetValuePrefix")
}

// The error event arrives while a poll is in flight; the poll then returns the earlier state and no reason.
func TestWaitForStateReportsTheErrorReasonCarriedByTheStateEvent(t *testing.T) {
	var sandbox *Sandbox
	reason := "disk full"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sandbox.handleEvent(common.SandboxEvent{
			Type: common.SandboxEventStateUpdated,
			StateEvent: &common.SandboxStateEvent{
				Sandbox:  apiclient.Sandbox{Id: "sb", ErrorReason: &reason},
				NewState: apiclient.SANDBOXSTATE_ERROR,
			},
		})
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STARTING))
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox = newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTING, "us", 0, -1, false, nil)

	err := sandbox.doWaitForStart(context.Background(), 5*time.Second)
	require.EqualError(t, err, "sandbox entered error state: error, error reason: disk full")
}

func TestStateEventWithoutAnErrorReasonClearsIt(t *testing.T) {
	reason := "transient"
	sandbox := newSandboxForTest(nil, "sb", "sandbox", apiclient.SANDBOXSTATE_ERROR, "us", 0, -1, false, nil)
	sandbox.ErrorReason = &reason

	sandbox.handleEvent(common.SandboxEvent{
		Type: common.SandboxEventStateUpdated,
		StateEvent: &common.SandboxStateEvent{
			Sandbox:  apiclient.Sandbox{Id: "sb"},
			NewState: apiclient.SANDBOXSTATE_STARTED,
		},
	})

	assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, sandbox.currentState())
	assert.Nil(t, sandbox.ErrorReason)
}

func TestWaitForStateCachedErrorRecoversAfterRefresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STARTED))
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_ERROR, "us", 0, -1, false, nil)

	err := sandbox.waitForState(
		context.Background(),
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_STARTED},
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_ERROR, apiclient.SANDBOXSTATE_BUILD_FAILED},
		false,
	)
	require.NoError(t, err)
	assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, sandbox.State)
}

func TestWaitForStateNearZeroTimeoutRefreshes(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STARTED))
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_CREATING, "us", 0, -1, false, nil)

	err := sandbox.doWaitForStart(context.Background(), 50*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, sandbox.State)
}

func TestPauseLandingInStoppedResolves(t *testing.T) {
	var getCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_PAUSING))
		case http.MethodGet:
			getCount++
			state := apiclient.SANDBOXSTATE_PAUSING
			if getCount > 1 {
				state = apiclient.SANDBOXSTATE_STOPPED
			}
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
	err := sandbox.doPauseWithTimeout(context.Background(), 2*time.Second)
	require.NoError(t, err)
	assert.Equal(t, apiclient.SANDBOXSTATE_STOPPED, sandbox.State)
}

func TestDeleteFireAndForget(t *testing.T) {
	var getCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			getCount++
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_DESTROYING))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
	err := sandbox.doDeleteWithTimeout(context.Background(), 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, 0, getCount, "Delete must not poll for state")
}

func TestDeleteAndWaitBlocksUntilDestroyed(t *testing.T) {
	var getCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_DESTROYING))
		case http.MethodGet:
			getCount++
			state := apiclient.SANDBOXSTATE_DESTROYING
			if getCount > 1 {
				state = apiclient.SANDBOXSTATE_DESTROYED
			}
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
	err := sandbox.doDeleteAndWait(context.Background(), 3*time.Second)
	require.NoError(t, err)
	assert.Equal(t, apiclient.SANDBOXSTATE_DESTROYED, sandbox.State)
	assert.Greater(t, getCount, 0, "DeleteAndWait must poll for state")
}

func TestDeleteAndWaitSucceedsWhenDestroyedTargetHasQueueTimeoutMarker(t *testing.T) {
	var getCount int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodDelete:
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_DESTROYING))
		case http.MethodGet:
			getCount++
			payload := testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_DESTROYING)
			if getCount > 1 {
				payload["state"] = apiclient.SANDBOXSTATE_DESTROYED
				payload["queueTimeout"] = 4
				payload["queueTimedOutAt"] = "2026-09-29T10:10:00.000Z"
			}
			writeJSONResponse(t, w, http.StatusOK, payload)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
	err := sandbox.doDeleteAndWait(context.Background(), 3*time.Second)
	require.NoError(t, err)
	assert.Equal(t, apiclient.SANDBOXSTATE_DESTROYED, sandbox.State)
}

func TestPauseTimeoutReturnsDaytonaTimeoutError(t *testing.T) {
	// Server always returns PAUSING — pause never completes.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_PAUSING))
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)
	err := sandbox.doPauseWithTimeout(context.Background(), 200*time.Millisecond)
	require.Error(t, err)

	require.ErrorIs(t, err, errors.ErrTimeout, "pause timeout must match ErrTimeout, got %T", err)
	assert.Contains(t, err.Error(), "pause")
}

func TestPauseCancellationIsNotReportedAsTimeout(t *testing.T) {
	// Server always returns PAUSING — pause never completes on its own.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_PAUSING))
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	err := sandbox.doPauseWithTimeout(ctx, 30*time.Second)
	require.Error(t, err)

	require.False(t, stderrors.Is(err, errors.ErrTimeout), "explicit cancellation must not match ErrTimeout, got %v", err)
	require.ErrorIs(t, err, context.Canceled)
}

func TestWaitForStartCancellationIsNotReportedAsTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_STARTING))
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTING, "us", 0, -1, false, nil)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	err := sandbox.doWaitForStart(ctx, 30*time.Second)
	require.Error(t, err)

	require.False(t, stderrors.Is(err, errors.ErrTimeout), "explicit cancellation must not match ErrTimeout, got %v", err)
	require.ErrorIs(t, err, context.Canceled)
}

func TestWaitForStateFinalRefreshWithFreshContext(t *testing.T) {
	// First GET returns non-target so the t=0 poll doesn't short-circuit;
	// subsequent GETs return the target state for the final refresh.
	var getCount int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(atomic.AddInt32(&getCount, 1))
		state := apiclient.SANDBOXSTATE_CREATING
		if n > 1 {
			state = apiclient.SANDBOXSTATE_STARTED
		}
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
	}))
	defer server.Close()

	client := createTestClientWithServer(t, server)
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_CREATING, "us", 0, -1, false, nil)

	// 50ms timeout expires before the 100ms poll interval, forcing ctx.Done().
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	err := sandbox.waitForState(
		ctx,
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_STARTED},
		[]apiclient.SandboxState{apiclient.SANDBOXSTATE_ERROR},
		false,
	)
	require.NoError(t, err, "final refresh on fresh context must observe target state")
	assert.Equal(t, apiclient.SANDBOXSTATE_STARTED, sandbox.State)
}

// newHangingGetServer answers POSTs and the first answeredGets GETs with a
// sandbox in state, then holds every later GET open until the client gives up,
// so the wait loop's deadline or cancellation fires while a refresh request is
// in flight.
func newHangingGetServer(t *testing.T, state apiclient.SandboxState, answeredGets int32) *httptest.Server {
	t.Helper()
	done := make(chan struct{})
	var gets int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || atomic.AddInt32(&gets, 1) <= answeredGets {
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
			return
		}
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(done) })
	return server
}

// A deadline that fires during an in-flight refresh is classified as a timeout,
// the same as one that fires between polls (it used to surface as a raw
// status-0 transport error because the cause was not unwrappable).
func TestWaitForStartDeadlineDuringRefreshIsTimeout(t *testing.T) {
	client := createTestClientWithServer(t, newHangingGetServer(t, apiclient.SANDBOXSTATE_STARTING, 0))
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTING, "us", 0, -1, false, nil)

	err := sandbox.doWaitForStart(context.Background(), 300*time.Millisecond)
	require.Error(t, err)
	require.ErrorIs(t, err, errors.ErrTimeout)
	require.Contains(t, err.Error(), "Sandbox did not start within 300ms")
}

func TestWaitForStartCancellationDuringRefreshIsCanceled(t *testing.T) {
	client := createTestClientWithServer(t, newHangingGetServer(t, apiclient.SANDBOXSTATE_STARTING, 0))
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTING, "us", 0, -1, false, nil)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(150*time.Millisecond, cancel)
	err := sandbox.doWaitForStart(ctx, 30*time.Second)
	require.Error(t, err)
	require.False(t, stderrors.Is(err, errors.ErrTimeout), "cancellation must not match ErrTimeout, got %v", err)
	require.ErrorIs(t, err, context.Canceled)
}

func TestPauseDeadlineDuringRefreshIsTimeout(t *testing.T) {
	client := createTestClientWithServer(t, newHangingGetServer(t, apiclient.SANDBOXSTATE_PAUSING, 1))
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)

	err := sandbox.doPauseWithTimeout(context.Background(), 300*time.Millisecond)
	require.Error(t, err)
	require.ErrorIs(t, err, errors.ErrTimeout)
	require.Contains(t, err.Error(), "Sandbox pause did not complete within 300ms")
}

// newFailingGetServer answers POSTs and the first answeredGets GETs with a
// sandbox in state, then fails every later GET with fail.
func newFailingGetServer(t *testing.T, state apiclient.SandboxState, answeredGets int32, fail http.HandlerFunc) *httptest.Server {
	t.Helper()
	var gets int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || atomic.AddInt32(&gets, 1) <= answeredGets {
			writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", state))
			return
		}
		fail(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func resetConnection(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		panic(err) // httptest's ResponseWriter always supports hijacking
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0) // close with RST, not FIN
	}
	_ = conn.Close()
}

// A transport failure while Pause / snapshot is waiting stays reachable through
// the "<operation> failed" wrapper, so callers can classify it for a retry.
func TestPauseAndSnapshotWaitTransportFailureIsUnwrappable(t *testing.T) {
	for name, tc := range map[string]struct {
		state  apiclient.SandboxState
		run    func(*Sandbox) error
		prefix string
	}{
		"pause": {apiclient.SANDBOXSTATE_PAUSING, func(s *Sandbox) error {
			return s.doPauseWithTimeout(context.Background(), 5*time.Second)
		}, "Sandbox pause failed: "},
		"snapshot": {apiclient.SANDBOXSTATE_SNAPSHOTTING, func(s *Sandbox) error {
			return s.doCreateSnapshotWithTimeout(context.Background(), "snap", 5*time.Second)
		}, "Sandbox snapshot failed: "},
	} {
		t.Run(name, func(t *testing.T) {
			client := createTestClientWithServer(t, newFailingGetServer(t, tc.state, 1, resetConnection))
			sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)

			err := tc.run(sandbox)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.prefix)
			require.ErrorIs(t, err, syscall.ECONNRESET)
			var urlErr *url.Error
			require.True(t, stderrors.As(err, &urlErr), "*url.Error must be reachable, got %v", err)
		})
	}
}

// An API error during the Pause wait keeps its pre-existing classification: the
// wrapper exposes no cause, so it does not newly match the inner sentinel.
func TestPauseWaitAPIErrorDoesNotLeakInnerSentinel(t *testing.T) {
	client := createTestClientWithServer(t, newFailingGetServer(t, apiclient.SANDBOXSTATE_PAUSING, 1, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONResponse(t, w, http.StatusInternalServerError, map[string]any{"message": "boom", "statusCode": 500})
	}))
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)

	err := sandbox.doPauseWithTimeout(context.Background(), 5*time.Second)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Sandbox pause failed: ")
	require.False(t, stderrors.Is(err, errors.ErrInternalServer), "inner sentinel must stay hidden, got %v", err)
	require.Nil(t, stderrors.Unwrap(err), "an API error exposes no cause")
}

// A local wait failure (the sandbox reaching an error state) exposes no cause.
func TestPauseWaitErrorStateExposesNoCause(t *testing.T) {
	client := createTestClientWithServer(t, newFailingGetServer(t, apiclient.SANDBOXSTATE_PAUSING, 1, func(w http.ResponseWriter, _ *http.Request) {
		writeJSONResponse(t, w, http.StatusOK, testSandboxPayload("sb", "sandbox", apiclient.SANDBOXSTATE_ERROR))
	}))
	sandbox := newSandboxForTest(client, "sb", "sandbox", apiclient.SANDBOXSTATE_STARTED, "us", 0, -1, false, nil)

	err := sandbox.doPauseWithTimeout(context.Background(), 5*time.Second)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Sandbox pause failed: sandbox entered error state")
	require.Nil(t, stderrors.Unwrap(err), "a local wait error exposes no cause")
}

func TestSandboxGetMetricsAnalyticsAPIErrors(t *testing.T) {
	cases := []struct {
		status     int
		message    string
		retryAfter string
		sentinel   error
	}{
		{http.StatusNotFound, "Sandbox not found", "", errors.ErrNotFound},
		{http.StatusTooManyRequests, "Daytona API rate limit exceeded", "10", errors.ErrRateLimit},
		{http.StatusUnauthorized, "Unauthorized", "", errors.ErrAuthentication},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			var requests atomic.Int32
			analytics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/organization/org-1/sandbox/test-id/telemetry/metrics", r.URL.Path)
				assert.Equal(t, "Bearer test-api-key", r.Header.Get("Authorization"))
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				writeJSONResponse(t, w, tc.status, map[string]string{"message": tc.message})
			}))
			defer analytics.Close()
			api := httptest.NewServer(http.NotFoundHandler())
			defer api.Close()

			client := createTestClientWithServer(t, api)
			client.analyticsAPIURL = analytics.URL
			client.analyticsAPIURLFetched = true
			sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)
			sandbox.OrganizationId = "org-1"

			_, err := sandbox.GetMetrics(context.Background(), nil, nil)

			require.Error(t, err)
			assert.ErrorIs(t, err, tc.sentinel)
			var de *errors.DaytonaError
			require.True(t, stderrors.As(err, &de))
			assert.Equal(t, tc.status, de.StatusCode)
			assert.Equal(t, tc.message, de.Message)
			assert.Equal(t, tc.retryAfter, de.Headers.Get("Retry-After"))
			assert.Equal(t, int32(1), requests.Load())
		})
	}
}

func TestSandboxGetMetricsAnalyticsURLRules(t *testing.T) {
	var requests atomic.Int32
	analytics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, "Bearer test-api-key", r.Header.Get("Authorization"))
		writeJSONResponse(t, w, http.StatusOK, []any{})
	}))
	defer analytics.Close()
	api := httptest.NewServer(http.NotFoundHandler())
	defer api.Close()

	metricsFrom := func(apiURL string) ([]SandboxMetrics, error) {
		client := createTestClientWithServer(t, api)
		client.apiURL = apiURL
		// Every connection goes to the local analytics server, whatever host the URL names.
		transport := client.httpClient.Transport.(*http.Transport)
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, analytics.Listener.Addr().String())
		}
		client.analyticsAPIURL = "http://192.0.2.1/analytics"
		client.analyticsAPIURLFetched = true
		sandbox := newSandboxForTest(client, "test-id", "test", apiclient.SANDBOXSTATE_STARTED, "us-east-1", 60, -1, false, nil)
		sandbox.OrganizationId = "org-1"
		return sandbox.GetMetrics(context.Background(), nil, nil)
	}

	_, err := metricsFrom("https://app.daytona.example/api")
	require.Error(t, err)
	assert.Contains(t, err.Error(), refusedAnalyticsURL)
	assert.NotContains(t, err.Error(), "192.0.2.1")
	assert.NotContains(t, err.Error(), "test-api-key")
	assert.Equal(t, int32(0), requests.Load())

	metrics, err := metricsFrom("http://api.internal/api")
	require.NoError(t, err)
	assert.Empty(t, metrics)
	assert.Equal(t, int32(1), requests.Load())
}
