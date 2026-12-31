// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCreate_whenAllLinuxOptionsAreGiven(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]any{"id": "created", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)
	ceiling := 2.5
	memoryMax, diskMax := int64(2304), int64(10752)
	spot, blocked, provision := false, true, 120*time.Second
	labels := map[string]string{"team": "sdk"}
	options := CreateOptions{
		Name: "worker", Labels: labels, Region: "region-a", Wait: NoWait, CreateTimeout: &provision,
		IdempotencyKey: "request-123", Env: map[string]string{"MODE": "test"}, User: "worker",
		CPUArch: CPUArchARM64, CPUType: "performance", Spot: &spot,
		Resources: &Resources{
			CPU: 1.25, CPUMax: &ceiling, MemoryMiB: 1536, MemoryMaxMiB: &memoryMax,
			DiskMiB: 10240, DiskMaxMiB: &diskMax,
		},
		Ports: []PortMapping{{Port: 8080}, {Port: 53, Protocol: "udp"}},
		Volumes: []VolumeMount{
			{VolumeID: "vol", MountPath: "/data", Subpath: "sub", ReadOnly: true},
			{VolumeID: "disk", MountPath: "/disk"},
		},
		Secrets: []string{"registry"},
		LifecyclePolicy: &LifecyclePolicyOptions{
			Timeout: time.Hour, OnTimeout: LifecycleActionDelete,
			IdleExpiry: 2 * time.Minute, OnIdleTimeout: LifecycleActionDelete,
		},
		NetworkPolicy: &NetworkPolicySpec{BlockAll: &blocked, AllowCIDRs: []string{"10.0.0.0/8"}},
	}

	// When
	sandbox, err := client.Create(t.Context(), "  img_base  ", &options)

	// Then
	require.NoError(t, err)
	require.Equal(t, "created", sandbox.ID())
	requests := fake.requests()
	require.Len(t, requests, 1)
	require.Equal(t, "request-123", requests[0].Header.Get("Idempotency-Key"))
	require.Equal(t, "region-a", requests[0].Header.Get("X-Daytona-Region"))
	require.JSONEq(t, `{
		"name":"worker","image":"img_base","labels":{"team":"sdk","name":"worker"},
		"region_id":"region-a","wait_seconds":0,"create_timeout_seconds":120,
		"env":{"MODE":"test"},"user":"worker","cpu_arch":"arm64","cpu_type":"performance","spot":false,
		"cpu":1.25,"cores_max":2.5,"memory_mib":1536,"memory_max_mib":2304,"disk_mib":10240,"disk_max_mib":10752,
		"ports":[{"port":8080,"proto":"tcp"},{"port":53,"proto":"udp"}],
		"volumes":[{"volume":"vol","mount_path":"/data","subpath":"sub","read_only":true},{"volume":"disk","mount_path":"/disk"}],
		"secrets":["registry"],"network_policy":{"block_all":true,"allow_cidrs":["10.0.0.0/8"]},
		"lifecycle_policy":{"timeout_seconds":3600,"on_timeout":"delete","idle_expiry_seconds":120,"on_idle_timeout":"delete"}
	}`, string(requests[0].Body))
	require.Equal(t, map[string]string{"team": "sdk"}, labels)
}

func TestCreateFromSnapshot_whenOptionsAreGiven(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/from-snapshot": jsonHandler(t, map[string]any{"id": "restored", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)
	timeout := WaitForever

	// When
	sandbox, err := client.CreateFromSnapshot(t.Context(), " snap_base ", &CreateFromSnapshotOptions{
		Name: "restored", Labels: map[string]string{}, Region: "region-b", Wait: time.Second,
		Ports: []PortMapping{}, CreateTimeout: &timeout,
		LifecyclePolicy: &LifecyclePolicyOptions{IdleExpiry: NoTimeout},
	})

	// Then
	require.NoError(t, err)
	require.Equal(t, &SnapshotRef{ID: "snap_base"}, sandbox.Info().Snapshot)
	request := fake.requests()[0]
	require.Equal(t, "region-b", request.Header.Get("X-Daytona-Region"))
	require.Equal(t, "name:restored", request.Header.Get("Idempotency-Key"))
	require.JSONEq(t, `{"name":"restored","labels":{"name":"restored"},"region_id":"region-b",
		"snapshot":"snap_base","wait_seconds":1,"ports":[],"create_timeout_seconds":-1,
		"lifecycle_policy":{"idle_expiry_seconds":-1}}`, string(request.Body))
}

func TestCreateMacOS_whenOptionsAreGiven(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/macos": jsonHandler(t, map[string]any{
			"id": "mac", "status": "running", "reservation_id": "res", "class": "linux",
		}),
	})
	client := newTestClient(t, fake.Server)
	persistent, renew, provision := true, false, time.Duration(0)

	// When
	sandbox, err := client.CreateMacOS(t.Context(), " base-macos ", &CreateMacOSOptions{
		Name: "mac", Region: "region-c", Wait: NoWait, CreateTimeout: &provision,
		Persistent: &persistent, Reservation: "new", AutoRenew: &renew, Model: "m4pro-12c-24g",
		CACertificates: []string{"-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n"},
		Resources:      &MacOSResources{CPU: 6, MemoryMiB: 8704, DiskMiB: 82432},
		Desktop:        &MacOSDesktopConfig{Resolution: &DesktopResolution{Width: 1600, Height: 900}},
		Env:            map[string]string{}, Secrets: []string{}, Volumes: []VolumeMount{},
		Ports: []PortMapping{{Port: 5900}}, ClearNetworkPolicy: true,
		LifecyclePolicy: &LifecyclePolicyOptions{Timeout: time.Hour, OnTimeout: LifecycleActionStop},
	})

	// Then
	require.NoError(t, err)
	require.Equal(t, SandboxClassMacOS, sandbox.Info().Class)
	require.Equal(t, "res", sandbox.Info().ReservationID)
	require.JSONEq(t, `{"name":"mac","image":"base-macos","labels":{"name":"mac"},"region_id":"region-c",
		"wait_seconds":0,"create_timeout_seconds":0,
		"persistent":true,"reservation":"new","auto_renew":false,"model":"m4pro-12c-24g",
		"desktop":{"resolution":{"width":1600,"height":900}},
		"ca_certificates":["-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n"],"cores":6,"memory_mib":8704,"disk_mib":82432,
		"env":{},"secrets":[],"volumes":[],"ports":[{"port":5900,"proto":"tcp"}],"network_policy":null,
		"lifecycle_policy":{"timeout_seconds":3600,"on_timeout":"stop"}}`, string(fake.requests()[0].Body))
}

func TestCreate_whenDefaultsAreUsed(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]any{"id": "sbx", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)

	// When
	_, err := client.Create(t.Context(), "", nil)

	// Then
	require.NoError(t, err)
	request := fake.requests()[0]
	var body map[string]any
	require.NoError(t, json.Unmarshal(request.Body, &body))
	require.Len(t, body, 1)
	require.InDelta(t, 60, body["wait_seconds"], 0)
	require.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`,
		request.Header.Get("Idempotency-Key"))
}

func TestCreate_whenExplicitEmptyCollectionsAreGiven(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes": jsonHandler(t, map[string]any{"id": "sbx", "status": "running"}),
	})
	client := newTestClient(t, fake.Server)

	// When
	_, err := client.Create(t.Context(), "", &CreateOptions{
		IdempotencyKey: "empty", Wait: NoWait, Ports: []PortMapping{}, Volumes: []VolumeMount{},
		Secrets: []string{}, Env: map[string]string{}, Labels: map[string]string{},
		NetworkPolicy: &NetworkPolicySpec{},
	})

	// Then
	require.NoError(t, err)
	require.JSONEq(t, `{"wait_seconds":0,"ports":[],"volumes":[],
		"secrets":[],"env":{},"labels":{},"network_policy":{}}`, string(fake.requests()[0].Body))
}

func TestCreateSecretAttachments(t *testing.T) {
	for _, creator := range []struct {
		name string
		path string
		call func(*Client, []SandboxSecretAttachment) (*Sandbox, error)
	}{
		{"linux", "/sandboxes", func(c *Client, attachments []SandboxSecretAttachment) (*Sandbox, error) {
			return c.Create(t.Context(), "base", &CreateOptions{Wait: NoWait, SecretAttachments: attachments})
		}},
		{"macos", "/sandboxes/macos", func(c *Client, attachments []SandboxSecretAttachment) (*Sandbox, error) {
			return c.CreateMacOS(t.Context(), "base", &CreateMacOSOptions{Wait: NoWait, SecretAttachments: attachments})
		}},
		{"windows", "/sandboxes/windows", func(c *Client, attachments []SandboxSecretAttachment) (*Sandbox, error) {
			return c.CreateWindows(t.Context(), "base", &CreateWindowsOptions{Wait: NoWait, SecretAttachments: attachments})
		}},
	} {
		t.Run(creator.name, func(t *testing.T) {
			fake := newFakeServer(t, map[string]http.HandlerFunc{
				"POST " + creator.path: jsonHandler(t, map[string]string{"id": "sbx", "status": "running"}),
			})
			client := newTestClient(t, fake.Server)
			attachments := []SandboxSecretAttachment{
				{Name: "SERVICE_KEY", Env: "APP_TOKEN"},
				{Name: "PLAIN"},
				{Name: "EMPTY_ENV", Env: ""},
				{Name: "SERVICE_KEY", Env: "SECOND_TOKEN"},
			}
			original := slices.Clone(attachments)

			_, err := creator.call(client, attachments)

			require.NoError(t, err)
			requests := fake.requests()
			require.Len(t, requests, 1)
			require.JSONEq(t, `{"image":"base","wait_seconds":0,"secrets":[
				{"name":"SERVICE_KEY","env":"APP_TOKEN"},{"name":"PLAIN"},
				{"name":"EMPTY_ENV"},{"name":"SERVICE_KEY","env":"SECOND_TOKEN"}]}`, string(requests[0].Body))
			require.Equal(t, original, attachments)
		})
	}
}

func TestSecretAttachmentsRejectInvalidCreateInputsBeforeRequest(t *testing.T) {
	for _, test := range []struct {
		name string
		opts CreateOptions
	}{
		{"conflicting fields", CreateOptions{Secrets: []string{}, SecretAttachments: []SandboxSecretAttachment{}}},
		{"empty name", CreateOptions{SecretAttachments: []SandboxSecretAttachment{{Name: ""}}}},
		{"invalid name UTF8", CreateOptions{SecretAttachments: []SandboxSecretAttachment{{Name: "never-echo\xff"}}}},
		{"invalid env UTF8", CreateOptions{SecretAttachments: []SandboxSecretAttachment{{Name: "KEY", Env: "never-echo\xff"}}}},
	} {
		for name, call := range map[string]func(*Client) (*Sandbox, error){
			"linux": func(c *Client) (*Sandbox, error) { return c.Create(t.Context(), "base", &test.opts) },
			"macos": func(c *Client) (*Sandbox, error) {
				return c.CreateMacOS(t.Context(), "base", &CreateMacOSOptions{
					Secrets: test.opts.Secrets, SecretAttachments: test.opts.SecretAttachments,
				})
			},
			"from build": func(c *Client) (*Sandbox, error) {
				return c.CreateFromBuild(t.Context(), NewImageBuilder("alpine"), &CreateFromBuildOptions{CreateOptions: test.opts})
			},
		} {
			t.Run(name+"/"+test.name, func(t *testing.T) {
				fake := newFakeServer(t, nil)
				sandbox, err := call(newTestClient(t, fake.Server))
				require.Nil(t, sandbox)
				require.ErrorIs(t, err, ErrBadRequest)
				var detail *Error
				require.ErrorAs(t, err, &detail)
				require.Equal(t, SourceSDK, detail.Source)
				require.NotContains(t, detail.Message, "never-echo")
				require.Empty(t, fake.requests())
			})
		}
	}
}

func TestCreateMacOS_modelNeedsReservationNew(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{})
	client := newTestClient(t, fake.Server)
	for _, options := range []*CreateMacOSOptions{
		{Model: "m4-10c-16g"},
		{Model: "m4-10c-16g", Reservation: "region-a:res-1"},
		{Model: "\xff", Reservation: "new"},
		{Model: " ", Reservation: "new"},
		{CACertificates: []string{"a", "b", "c", "d", "e"}},
		{CACertificates: []string{strings.Repeat("x", 16385)}},
		{CACertificates: []string{"\xff"}},
	} {
		// When
		_, err := client.CreateMacOS(t.Context(), "base-macos", options)
		// Then
		require.ErrorIs(t, err, ErrBadRequest)
	}
	require.Empty(t, fake.requests())
}

func TestCreateMacOS_sendsAnEmptyCACertificateList(t *testing.T) {
	// Given
	fake := newFakeServer(t, map[string]http.HandlerFunc{
		"POST /sandboxes/macos": jsonHandler(t, map[string]any{"id": "mac", "status": "running", "class": "macos"}),
	})
	client := newTestClient(t, fake.Server)
	// When
	_, err := client.CreateMacOS(t.Context(), "base-macos", &CreateMacOSOptions{Wait: NoWait, CACertificates: []string{}})
	require.NoError(t, err)
	_, err = client.CreateMacOS(t.Context(), "base-macos", &CreateMacOSOptions{Wait: NoWait})
	require.NoError(t, err)
	// Then
	requests := fake.requests()
	require.JSONEq(t, `[]`, string(requestField(t, requests[0].Body, "ca_certificates")))
	require.NotContains(t, string(requests[1].Body), "ca_certificates")
}
