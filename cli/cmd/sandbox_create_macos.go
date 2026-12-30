// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var macosDesktopSizes = map[string]struct{ width, height int32 }{
	"1280x800":  {1280, 800},
	"1600x900":  {1600, 900},
	"1920x1080": {1920, 1080},
}

var macosDesktopResolutions = slices.Sorted(maps.Keys(macosDesktopSizes))

func invalidMacosResolution() error {
	return cerr.Usage("--desktop-resolution (desktop.resolution) must be one of: %s", strings.Join(macosDesktopResolutions, ", "))
}

func newSandboxCreateMacosCommand() *cobra.Command {
	return newCreateSurfaceCommand(createSurface{
		use: "create-macos", short: "Create a macOS sandbox on a reserved Mac",
		long: "Create a macOS sandbox on a reserved Mac (POST /sandboxes/macos). The SDK twin is create_macos(image, …).\n" +
			"Each omitted size uses the Mac model's default size (DEFAULT_SIZE in mac-model list); a create from a captured image without --disk gets the image's disk size.\n" +
			"Stop and pause need --persistent. A start can run on any Mac of the organization; after a start on a different Mac, iCloud asks the user to sign in again. Delete erases the disk. A reservation end or a Mac failure stops a persistent sandbox that has started and never deletes it; a Mac failure can lose its most recent writes.\n" +
			"Examples:\n" +
			"  daytona sandbox create-macos --image base-macos\n" +
			"  daytona sandbox create-macos --image base-macos --reservation RESERVATION_ID --cores 10 --memory 16384 --disk 163840 --persistent\n" +
			"  daytona sandbox create-macos --image base-macos --block-all --allow-domain example.com\n" +
			"  daytona sandbox create-macos --image base-macos --outbound-proxy https://proxy.example.com --outbound-proxy-transparent-tcp",
		path: "/sandboxes/macos", secrets: true, macos: true, volumes: true, networkPolicy: true,
		decode: decodeAndCreateMacos,
		keys:   input.CheckKeysFor[gen.CreateMacosSandboxRequest],
	})
}

func decodeAndCreateMacos(cmd *cobra.Command, a *app.App, _ sandboxCreateFlags, body input.Body, headers http.Header) error {
	req, err := workload.DecodeBody[gen.CreateMacosSandboxRequest](body)
	if err != nil {
		return err
	}
	if err := checkMacosCreate(req); err != nil {
		return err
	}
	// Transparent TCP requires an existing reservation. Older APIs reject
	// the unknown proxy field rather than falling back to auto-reserve.
	if !usesTransparentTCP(req.NetworkPolicy) && (req.Reservation == nil || *req.Reservation == "" || *req.Reservation == "new") {
		if err := a.Confirm("buy", "a 24-hour Mac reservation billed to the organization if needed to create this sandbox"); err != nil {
			return err
		}
	}
	return postCreate(cmd, a, req, headers)
}

// checkMacosCreate refuses, before the purchase confirmation and any request,
// what the API would refuse in a macOS create (flags and --file alike).
func checkMacosCreate(req gen.CreateMacosSandboxRequest) error {
	minimums := []struct {
		value *int32
		flag  string
		min   int32
	}{{req.Cores, "--cores (cores)", 4}, {req.MemoryMib, "--memory (memory_mib)", 4096}, {req.DiskMib, "--disk (disk_mib)", 81920}}
	for _, m := range minimums {
		if m.value != nil && *m.value < m.min {
			return cerr.Usage("%s must be at least %d, got %d", m.flag, m.min, *m.value)
		}
	}
	if req.Desktop != nil && req.Desktop.Resolution != nil {
		size := req.Desktop.Resolution
		if _, ok := macosDesktopSizes[fmt.Sprintf("%dx%d", size.Width, size.Height)]; !ok {
			return invalidMacosResolution()
		}
	}
	if usesTransparentTCP(req.NetworkPolicy) {
		if err := checkTransparentTCPRules(req.NetworkPolicy); err != nil {
			return err
		}
		if req.Reservation != nil && *req.Reservation == "new" {
			return cerr.Usage("--%s (transparent_tcp) requires an existing reservation; omit --reservation new or pass a reservation ID", transparentTCPFlag)
		}
		if req.Volumes != nil && len(*req.Volumes) > 0 {
			return cerr.Usage("--%s (transparent_tcp) cannot be combined with --volume (volumes)", transparentTCPFlag)
		}
	}
	if req.AutoRenew != nil && (req.Reservation == nil || *req.Reservation != "new") {
		return cerr.Usage("--auto-renew (auto_renew) applies only with --reservation new")
	}
	if req.Model != nil && (req.Reservation == nil || *req.Reservation != "new") {
		return cerr.Usage("--model (model) applies only with --reservation new")
	}
	if req.Model != nil && strings.TrimFunc(*req.Model, isPythonSpace) == "" {
		return cerr.Usage("--model (model) must not be blank: omit it to buy the cheapest model that fits")
	}
	if req.CaCertificates != nil {
		if err := checkCACertificates(*req.CaCertificates); err != nil {
			return err
		}
	}
	if req.Volumes == nil {
		return nil
	}
	volumes := *req.Volumes
	if len(volumes) > 8 {
		return cerr.Usage("a macOS sandbox mounts at most 8 volumes, got %d", len(volumes))
	}
	for _, v := range volumes {
		if v.ReadOnly != nil && *v.ReadOnly {
			return cerr.Usage("volume %q: a macOS sandbox cannot mount a volume read-only", v.Volume)
		}
	}
	if len(volumes) > 0 && req.Persistent != nil && *req.Persistent {
		return cerr.Usage("a macOS sandbox with volumes cannot be persistent")
	}
	return nil
}

// isPythonSpace is Python's str.isspace set, which the SDKs' blank checks
// use: Unicode white space plus U+001C..U+001F.
func isPythonSpace(r rune) bool {
	return (r >= 0x1C && r <= 0x1F) || unicode.IsSpace(r)
}

const caCertificateFlag = "ca-certificate"

// The contract's bounds of ca_certificates: at most 4, each at most 16384
// characters. The API parses and checks the PEM itself.
const (
	maxCACertificates      = 4
	maxCACertificateRunes  = 16384
	maxCACertificateBytes  = maxCACertificateRunes * utf8.UTFMax
	caCertificateBoundHint = "at most 4 certificates of at most 16384 characters each"
)

// checkCACertificates holds the merged body's ca_certificates (flags or
// --file) to the contract's bounds before the purchase confirmation.
func checkCACertificates(certificates []string) error {
	if len(certificates) > maxCACertificates {
		return cerr.Usage("ca_certificates takes at most %d certificates, got %d", maxCACertificates, len(certificates))
	}
	for i, certificate := range certificates {
		if !utf8.ValidString(certificate) {
			return cerr.Usage("ca_certificates[%d] is not valid UTF-8", i)
		}
		if utf8.RuneCountInString(certificate) > maxCACertificateRunes {
			return cerr.Usage("ca_certificates[%d] is longer than %d characters", i, maxCACertificateRunes)
		}
	}
	return nil
}

// readCACertificates reads each --ca-certificate file as one PEM certificate.
// A file is read only up to the most bytes its longest allowed text can take,
// so a large file is refused without loading it; checkCACertificates then
// holds the result to the contract's bounds.
func readCACertificates(paths []string) ([]string, error) {
	if len(paths) > maxCACertificates {
		return nil, cerr.Usage("--ca-certificate takes %s, got %d files", caCertificateBoundHint, len(paths))
	}
	certificates := make([]string, 0, len(paths))
	for _, path := range paths {
		content, err := readBounded(path, maxCACertificateBytes)
		if err != nil {
			return nil, err
		}
		if len(content) > maxCACertificateBytes {
			return nil, cerr.Usage("--ca-certificate %s is longer than %d characters", path, maxCACertificateRunes)
		}
		if !utf8.Valid(content) {
			return nil, cerr.Usage("--ca-certificate %s is not valid UTF-8 text", path)
		}
		if utf8.RuneCount(content) > maxCACertificateRunes {
			return nil, cerr.Usage("--ca-certificate %s is longer than %d characters", path, maxCACertificateRunes)
		}
		certificates = append(certificates, string(content))
	}
	return certificates, nil
}

// readBounded reads at most limit+1 bytes of path, so a caller can tell a file
// longer than limit without reading the rest of it.
func readBounded(path string, limit int64) ([]byte, error) {
	file, err := os.Open(path) //nolint:gosec // The caller names the file to send.
	if err != nil {
		return nil, cerr.Wrap(cerr.ExitUsage, err, "--ca-certificate: read %s: %v", path, err)
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, cerr.Wrap(cerr.ExitUsage, err, "--ca-certificate: read %s: %v", path, err)
	}
	return content, nil
}

func macosCreateLifecycleFlags(f *pflag.FlagSet, flags *sandboxCreateFlags) {
	f.StringVar(&flags.onLifecycleTTL, "on-lifecycle-timeout", "", "action when --lifecycle-timeout elapses: delete, or stop with --persistent")
	f.StringVar(&flags.onIdleTimeout, "on-idle-timeout", "", "action when --idle-timeout elapses: delete, or stop with --persistent")
	flagPlaceholder(f, "on-lifecycle-timeout", "ACTION")
	flagPlaceholder(f, "on-idle-timeout", "ACTION")
}

func macosCreateFlags(f *pflag.FlagSet, flags *sandboxCreateFlags) {
	addTransparentTCPFlag(f)
	f.Int32Var(&flags.cores, "cores", 0, "CPU cores, minimum 4; a Mac core is one CPU of the Mac (default: the Mac model's default size)")
	f.Int32Var(&flags.memory, "memory", 0, "memory in MiB, minimum 4096 (default: the Mac model's default size)")
	f.Int32Var(&flags.disk, "disk", 0, "whole sandbox disk in MiB, macOS included, minimum 81920 (default: the Mac model's default size, or the image's disk size for a captured image)")
	f.StringArrayVar(&flags.env, "env", nil, "environment variable KEY=VALUE (repeatable); any code in the sandbox can read it, so pass HTTPS API credentials with --secret")
	f.BoolVar(&flags.persistent, "persistent", false, "keep the disk and machine across stop/start on any Mac of the organization, and memory across pause/resume; delete erases the disk. A reservation end or a Mac failure stops a persistent sandbox that has started and never deletes it, though a Mac failure can lose its most recent writes; an ephemeral sandbox ends with its reservation or a failed Mac.")
	f.StringVar(&flags.reservation, "reservation", "", "target an existing reservation by ID; new buys the cheapest fitting model; omitted may buy if none fits (confirmation required unless --yes)")
	f.BoolVar(&flags.autoRenew, "auto-renew", false, autoRenewUsage+"; only with --reservation new")
	f.StringArrayVar(&flags.caCertFiles, caCertificateFlag, nil, "PEM file of a CA certificate the sandbox's processes and egress proxy trust for TLS (repeatable, at most 4; apps that use the macOS system trust store do not trust it)")
	f.StringVar(&flags.macModel, "model", "", "Mac model to buy, from mac-model list; only with --reservation new (default: the cheapest available model that fits)")
	f.StringVar(&flags.macResolution, "desktop-resolution", "", "desktop size in pixels: "+strings.Join(macosDesktopResolutions, ", ")+"; requires the reservation feature desktop_resolution (see daytona reservation get ID); omit for 1280x800")
	flagPlaceholder(f, "desktop-resolution", "WIDTHxHEIGHT")
	flagPlaceholder(f, "cores", "N")
	flagPlaceholder(f, "memory", "MIB")
	flagPlaceholder(f, "disk", "MIB")
	flagPlaceholder(f, "reservation", "ID|new")
	flagPlaceholder(f, "model", "MODEL")
	flagPlaceholder(f, caCertificateFlag, "FILE")
	// The placeholder hides the slice type from pflag, which would print an
	// empty list as "(default [])".
	f.Lookup(caCertificateFlag).DefValue = ""
}
