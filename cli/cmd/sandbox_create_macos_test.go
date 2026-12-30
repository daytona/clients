// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestSandboxCreateMacos_sizesReservationAndPersistence(t *testing.T) {
	created := `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"33333333-3333-3333-3333-333333333333","name":"macbox","status":"pending","region_id":"us","wait_cap_seconds":3,"reservation_id":null,"access_token":"mac-create-secret"}`
	stdout, stderr, err := runCLI(t, []string{
		"sandbox", "create-macos", "--image", "base-macos", "--reservation", "region-a:res-1", "--cores", "10", "--memory", "16384", "--disk", "163840", "--persistent", "--secret", "API_KEY", "--no-wait",
		"--desktop-resolution", "1920x1080",
	}, []expectedRequest{{
		method:   http.MethodPost,
		path:     "/sandboxes/macos",
		status:   202,
		bodyJSON: `{"image":"base-macos","reservation":"region-a:res-1","cores":10,"memory_mib":16384,"disk_mib":163840,"persistent":true,"secrets":["API_KEY"],"desktop":{"resolution":{"width":1920,"height":1080}}}`,
		response: created,
	}, {method: http.MethodGet, path: "/sandboxes/33333333-3333-3333-3333-333333333333", status: 200, response: sandboxDetailFixture("33333333-3333-3333-3333-333333333333", "macos", "pending")}})
	require.NoError(t, err)
	require.JSONEq(t, sandboxDetailFixture("33333333-3333-3333-3333-333333333333", "macos", "pending"), stdout)
	require.NotContains(t, requireJSONStdout(t, stdout), "access_token")
	require.NotContains(t, stdout, "mac-create-secret")
	require.NotContains(t, stderr, "mac-create-secret")

	// Unsized: every axis stays absent; --auto-renew rides with --reservation new.
	_, _, err = runCLI(t, []string{"sandbox", "create-macos", "--yes", "--image", "base-macos", "--reservation", "new", "--auto-renew", "--model", "m4pro-12c-24g", "--on-lifecycle-timeout", "delete", "--lifecycle-timeout", "1h", "--no-wait"}, []expectedRequest{{
		method:   http.MethodPost,
		path:     "/sandboxes/macos",
		status:   202,
		bodyJSON: `{"image":"base-macos","reservation":"new","auto_renew":true,"model":"m4pro-12c-24g","lifecycle_policy":{"timeout_seconds":3600,"on_timeout":"delete"}}`,
		response: created,
	}, {method: http.MethodGet, path: "/sandboxes/33333333-3333-3333-3333-333333333333", status: 200, response: sandboxDetailFixture("33333333-3333-3333-3333-333333333333", "macos", "pending")}})
	require.NoError(t, err)
}

func TestSandboxCreateMacos_checksDesktopBeforePurchase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "create.json")
	require.NoError(t, os.WriteFile(path, []byte(`{"image":"base-macos","desktop":{"resolution":{"width":1600}}}`), 0o600))
	for _, args := range [][]string{
		{"--image", "base-macos", "--desktop-resolution", "1280x720"},
		{"--image", "base-macos", "--desktop-resolution", "1600x900px"},
		{"--file", path},
	} {
		_, _, err := runCLI(t, append([]string{"sandbox", "create-macos", "--no-wait"}, args...), nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
		require.ErrorContains(t, err, "--desktop-resolution (desktop.resolution) must be one of: 1280x800, 1600x900, 1920x1080")
	}
}

func TestSandboxCreateMacos_modelNeedsReservationNew(t *testing.T) {
	for _, args := range [][]string{{"--model", "m4-10c-16g"}, {"--model", "m4-10c-16g", "--reservation", "region-a:res-1"}} {
		_, _, err := runCLI(t, append([]string{"sandbox", "create-macos", "--yes", "--image", "base-macos", "--no-wait"}, args...), nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", args)
		require.Equal(t, "error: --model (model) applies only with --reservation new\n", stderrOf(err), "%v", args)
	}
	for _, model := range []string{"", " ", "\x1c\x1f", "\u00a0"} {
		_, _, err := runCLI(t, []string{"sandbox", "create-macos", "--yes", "--image", "base-macos", "--no-wait", "--reservation", "new", "--model", model}, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%q", model)
		require.Equal(t, "error: --model (model) must not be blank: omit it to buy the cheapest model that fits\n", stderrOf(err), "%q", model)
	}
}

func TestSandboxCreateMacos_caCertificateFiles(t *testing.T) {
	dir := t.TempDir()
	pem := "-----BEGIN CERTIFICATE-----\nAA==\n-----END CERTIFICATE-----\n"
	first, second := filepath.Join(dir, "a.pem"), filepath.Join(dir, "b.pem")
	require.NoError(t, os.WriteFile(first, []byte(pem), 0o600))
	require.NoError(t, os.WriteFile(second, []byte(pem), 0o600))
	_, _, err := runCLI(t, []string{"sandbox", "create-macos", "--image", "base-macos", "--reservation", "region-a:res-1", "--no-wait",
		"--ca-certificate", first, "--ca-certificate", second}, []expectedRequest{{
		method: http.MethodPost, path: "/sandboxes/macos", status: 202,
		bodyJSON: `{"image":"base-macos","reservation":"region-a:res-1","ca_certificates":["` + strings.ReplaceAll(pem, "\n", `\n`) + `","` + strings.ReplaceAll(pem, "\n", `\n`) + `"]}`,
		response: proxyCreateResponse,
	}, {
		method: http.MethodGet, path: "/sandboxes/11111111-1111-1111-1111-111111111111", status: 200,
		response: sandboxDetailFixture("11111111-1111-1111-1111-111111111111", "macos", "pending"),
	}})
	require.NoError(t, err)

	long := filepath.Join(dir, "long.pem")
	require.NoError(t, os.WriteFile(long, []byte(strings.Repeat("x", 16385)), 0o600))
	// Far past the bound: refused after reading only the bound's bytes.
	huge := filepath.Join(dir, "huge.pem")
	require.NoError(t, os.WriteFile(huge, []byte(strings.Repeat("é", 70000)), 0o600))
	binary := filepath.Join(dir, "binary.der")
	require.NoError(t, os.WriteFile(binary, []byte{0x30, 0x82, 0xff, 0xfe}, 0o600))
	// 16384 two-byte characters are within the bound.
	wide := filepath.Join(dir, "wide.pem")
	require.NoError(t, os.WriteFile(wide, []byte(strings.Repeat("é", 16384)), 0o600))
	_, err = readCACertificates([]string{wide})
	require.NoError(t, err)
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{[]string{"--ca-certificate", filepath.Join(dir, "missing.pem")}, "--ca-certificate: read"},
		{[]string{"--ca-certificate", long}, "is longer than 16384 characters"},
		{[]string{"--ca-certificate", huge}, "is longer than 16384 characters"},
		{[]string{"--ca-certificate", binary}, "is not valid UTF-8 text"},
		{[]string{"--ca-certificate", first, "--ca-certificate", first, "--ca-certificate", first, "--ca-certificate", first, "--ca-certificate", first}, "takes at most 4 certificates"},
	} {
		_, _, err = runCLI(t, append([]string{"sandbox", "create-macos", "--image", "base-macos", "--reservation", "region-a:res-1", "--no-wait"}, tc.args...), nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", tc.args)
		require.ErrorContains(t, err, tc.message)
	}
}

// A --file body's ca_certificates is held to the same bounds before the
// purchase confirmation and any request.
func TestSandboxCreateMacos_checksFileCACertificates(t *testing.T) {
	dir := t.TempDir()
	for body, message := range map[string]string{
		`{"image":"base-macos","ca_certificates":["a","b","c","d","e"]}`:                  "ca_certificates takes at most 4 certificates, got 5",
		`{"image":"base-macos","ca_certificates":["` + strings.Repeat("x", 16385) + `"]}`: "ca_certificates[0] is longer than 16384 characters",
	} {
		path := filepath.Join(dir, "create.json")
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		_, _, err := runCLI(t, []string{"sandbox", "create-macos", "--file", path, "--no-wait"}, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
		require.Equal(t, "error: "+message+"\n", stderrOf(err))
	}
}

// macOS registers only the flags its request type has.
func TestSandboxCreateMacos_refusesFlagsOfOtherSurfaces(t *testing.T) {
	for _, flag := range [][]string{
		{"--cpu", "2"},
		{"--cores-max", "8"},
		{"--mem-max", "8192"},
		{"--disk-max", "1024"},
		{"--spot"},
		{"--cpu-arch", "arm64"},
		{"--cpu-type", "m4"},
		{"--user", "admin"},
	} {
		args := append([]string{"sandbox", "create-macos", "--image", "base-macos", "--no-wait"}, flag...)
		_, _, err := runCLI(t, args, nil)
		require.Error(t, err, "%v", flag)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err), "%v", flag)
	}
}

func TestSandboxCreateMacos_helpIsPublicAndComplete(t *testing.T) {
	parent, _, err := runCLI(t, []string{"sandbox", "--help"}, nil)
	require.NoError(t, err)
	require.Contains(t, parent, "create-macos")

	help, _, err := runCLI(t, []string{"sandbox", "create-macos", "--help"}, nil)
	require.NoError(t, err)
	text := squashSpaces(help)
	for _, line := range []string{
		"--cores N CPU cores, minimum 4; a Mac core is one CPU of the Mac (default: the Mac model's default size)",
		"--desktop-resolution WIDTHxHEIGHT desktop size in pixels: 1280x800, 1600x900, 1920x1080; requires the reservation feature desktop_resolution (see daytona reservation get ID); omit for 1280x800",
		"--disk MIB whole sandbox disk in MiB, macOS included, minimum 81920 (default: the Mac model's default size, or the image's disk size for a captured image)",
		"--memory MIB memory in MiB, minimum 4096 (default: the Mac model's default size)",
		"--reservation ID|new",
		"--auto-renew renew while a sandbox is active; only with --reservation new",
		"--model MODEL Mac model to buy, from mac-model list; only with --reservation new (default: the cheapest available model that fits)",
		"--persistent keep the disk and machine across stop/start on any Mac of the organization, and memory across pause/resume; delete erases the disk. A reservation end or a Mac failure stops a persistent sandbox that has started and never deletes it, though a Mac failure can lose its most recent writes; an ephemeral sandbox ends with its reservation or a failed Mac.",
		"Each omitted size uses the Mac model's default size (DEFAULT_SIZE in mac-model list); a create from a captured image without --disk gets the image's disk size.",
		"--on-lifecycle-timeout ACTION action when --lifecycle-timeout elapses: delete, or stop with --persistent",
		"--on-idle-timeout ACTION action when --idle-timeout elapses: delete, or stop with --persistent",
		"--lifecycle-timeout DURATION wall-clock lifetime (Go duration, e.g. 2h) until --on-lifecycle-timeout fires; re-arms on every start",
		"--timeout DURATION how long to wait for the operation to finish (Go duration); the server keeps working after it (default 10m)",
		"daytona sandbox create-macos --image base-macos",
		"daytona sandbox create-macos --image base-macos --reservation RESERVATION_ID --cores 10 --memory 16384 --disk 163840 --persistent",
		"daytona sandbox create-macos --image base-macos --block-all --allow-domain example.com",
		"--block-all network policy: deny all egress not explicitly allowed",
	} {
		require.Contains(t, text, line)
	}

	help, _, err = runCLI(t, []string{"reservation", "create", "--help"}, nil)
	require.NoError(t, err)
	require.Contains(t, squashSpaces(help), "--model MODEL Mac model slug from mac-model list (default: the region's default model; no upgrade)")
	require.Contains(t, squashSpaces(help), "--auto-renew renew while a sandbox is active")
	require.NotContains(t, help, "--reservation new")
	help, _, err = runCLI(t, []string{"sandbox", "create-macos", "--help"}, nil)
	require.NoError(t, err)
	require.Contains(t, squashSpaces(help), "--ca-certificate FILE PEM file")
	require.NotContains(t, help, "(default [])")
}

func TestSandboxCreateMacos_diskFullIsAConflict(t *testing.T) {
	message := "reservation region-a:res-1 has no free disk space for a new sandbox; delete a macOS sandbox on it, or choose another reservation"
	_, _, err := runCLI(t, []string{"sandbox", "create-macos", "--image", "base-macos", "--reservation", "region-a:res-1", "--no-wait"}, []expectedRequest{{
		method:   http.MethodPost,
		path:     "/sandboxes/macos",
		status:   409,
		bodyJSON: `{"image":"base-macos","reservation":"region-a:res-1"}`,
		response: `{"code":"MAC_DISK_FULL","message":"` + message + `","source":"DAYTONA_API"}`,
	}})
	require.Error(t, err)
	require.Equal(t, cerr.ExitConflict, cerr.ExitCode(err))
	require.Contains(t, stderrOf(err), message)
}

// The macOS create takes the Linux create's network-policy flags.
func TestSandboxCreateMacos_sendsNetworkPolicy(t *testing.T) {
	_, _, err := runCLI(t, []string{"sandbox", "create-macos", "--yes", "--image", "base-macos", "--block-all", "--allow-cidr", "93.184.215.14/32", "--allow-domain", "example.com", "--no-wait"}, []expectedRequest{{
		method:   http.MethodPost,
		path:     "/sandboxes/macos",
		status:   202,
		bodyJSON: `{"image":"base-macos","network_policy":{"block_all":true,"allow_cidrs":["93.184.215.14/32"],"allow_domains":["example.com"]}}`,
		response: `{"toolbox_proxy_url":"https://proxy.example/test-tools","id":"0b0e5a52-31f6-4c2e-9a1e-4c1d1f6a7b02","name":"mac","status":"pending","region_id":"us","wait_cap_seconds":3,"reservation_id":null}`,
	}, {method: http.MethodGet, path: "/sandboxes/0b0e5a52-31f6-4c2e-9a1e-4c1d1f6a7b02", status: 200, response: sandboxDetailFixture("0b0e5a52-31f6-4c2e-9a1e-4c1d1f6a7b02", "macos", "pending")}})
	require.NoError(t, err)

	// An allow list without default-deny would leave the sandbox open.
	_, _, err = runCLI(t, []string{"sandbox", "create-macos", "--image", "base-macos", "--allow-cidr", "93.184.215.14/32", "--no-wait"}, nil)
	require.Error(t, err)
	require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
}
