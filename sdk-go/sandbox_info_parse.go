// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"math"
	"strings"
	"time"
)

type sandboxObservation struct {
	info       SandboxInfo
	toolboxURL string
	// carried names the wire fields the response carried with a value (not
	// absent, not null); errorSent is whether it carried "error" at all
	// (null included).
	carried   map[string]bool
	errorSent bool
	// wake is what the response says about a pending start, resume or restart.
	wake wakeObservation
}

func parseSandbox(data json.RawMessage) (sandboxObservation, error) {
	object, err := parseObject(data, "sandbox")
	if err != nil {
		return sandboxObservation{}, err
	}
	result := sandboxObservation{carried: make(map[string]bool, len(object))}
	for key, value := range object {
		if present(value) {
			result.carried[key] = true
		}
	}
	_, result.errorSent = object["error"]
	if fieldErr := sandboxStrings(object, &result); fieldErr != nil {
		return result, fieldErr
	}
	if idErr := checkResponseID(result.info.ID); idErr != nil {
		return result, badRequest("sandbox response has an unusable id")
	}
	if strings.TrimSpace(result.info.RawClass) == "" {
		return result, badRequest("sandbox response is missing its class")
	}
	result.info.State = sandboxState(result.info.RawState)
	switch class := SandboxClass(result.info.RawClass); class {
	case SandboxClassLinux, SandboxClassMacOS, SandboxClassWindows, SandboxClassGPU:
		result.info.Class = class
	case SandboxClassUnknown:
		fallthrough
	default:
		result.info.Class = SandboxClassUnknown
	}
	if result.info.Region == "" {
		result.info.Region = regionOf(result.info.ID)
	}
	if fieldErr := sandboxResources(object, &result.info.Resources); fieldErr != nil {
		return result, fieldErr
	}
	if fieldErr := sandboxOptionalFields(object, &result.info); fieldErr != nil {
		return result, fieldErr
	}
	if fieldErr := sandboxTimestamps(object, &result.info); fieldErr != nil {
		return result, fieldErr
	}
	if fieldErr := sandboxWakeFields(object, &result); fieldErr != nil {
		return result, fieldErr
	}
	return result, nil
}

// isPythonSpace is Python's str.isspace set: the ambient trim set without
// the byte order mark.
func isPythonSpace(r rune) bool { return r != '\uFEFF' && isAmbientTrim(r) }

func sandboxStrings(object jsonObject, result *sandboxObservation) error {
	fields := []struct {
		name     string
		target   *string
		required bool
	}{
		{"id", &result.info.ID, true},
		{"class", &result.info.RawClass, true},
		{"name", &result.info.Name, true},
		{"status", &result.info.RawState, true},
		{"region_id", &result.info.Region, true},
		{"error", &result.info.Error, false},
		{"user", &result.info.User, false},
		{"forked_from", &result.info.ForkedFrom, false},
		{"reservation_id", &result.info.ReservationID, false},
		{"image_build_id", &result.info.ImageBuildID, false},
		{"toolbox_proxy_url", &result.toolboxURL, false},
		{"ssh_gateway_host", &result.info.SSHGatewayHost, false},
	}
	for _, entry := range fields {
		value, err := field[string](object, entry.name, entry.required)
		if err != nil {
			return err
		}
		*entry.target = value
	}
	gpuType, err := field[string](object, "gpu_type", false)
	if err != nil {
		return err
	}
	// Omitted when empty.
	result.info.CACertificateFingerprints, err = sandboxStringList(object, "ca_certificate_fingerprints", false)
	if err != nil {
		return err
	}
	result.info.GPUType = GPUType(gpuType)
	// A blank host is no host, as an absent one (Python's whitespace set, as
	// the other SDKs read it). Port 0 is no port, as the CLI reads it.
	if strings.TrimFunc(result.info.SSHGatewayHost, isPythonSpace) == "" {
		result.info.SSHGatewayHost = ""
	}
	port, err := integerField(object, "ssh_gateway_port", false)
	if err != nil {
		return err
	}
	// The contract's non-negative int32.
	if port < 0 || port > math.MaxInt32 {
		return badRequest("response field ssh_gateway_port is not a non-negative 32-bit integer")
	}
	result.info.SSHGatewayPort = int(port)
	if present(object["gpu_count"]) {
		count, countErr := integerField(object, "gpu_count", false)
		if countErr != nil {
			return countErr
		}
		// The contract's int32: wider values would wrap where int is 32 bits.
		if count < math.MinInt32 || count > math.MaxInt32 {
			return badRequest("response field gpu_count is not a 32-bit integer")
		}
		gpuCount := int(count)
		result.info.GPUCount = &gpuCount
	}
	known := &result.info.jsonKnown
	known.name = true
	known.error = present(object["error"])
	known.user = present(object["user"])
	known.forkedFrom = present(object["forked_from"])
	known.reservationID = present(object["reservation_id"])
	known.imageBuildID = present(object["image_build_id"])
	return nil
}

func sandboxResources(object jsonObject, resources *Resources) error {
	cpu, err := field[float64](object, "cpu", true)
	if err != nil {
		return err
	}
	cpuMax, err := field[float64](object, "cores_max", true)
	if err != nil {
		return err
	}
	resources.CPU, resources.CPUMax = cpu, &cpuMax
	memory, err := integerField(object, "memory_mib", true)
	if err != nil {
		return err
	}
	disk, err := integerField(object, "disk_mib", true)
	if err != nil {
		return err
	}
	resources.MemoryGiB, resources.DiskGiB = float64(memory)/1024, float64(disk)/1024
	resources.MemoryMiB, resources.DiskMiB = memory, disk
	for _, entry := range []struct {
		name   string
		target **float64
		mib    **int64
	}{
		{"memory_max_mib", &resources.MemoryMaxGiB, &resources.MemoryMaxMiB},
		{"disk_max_mib", &resources.DiskMaxGiB, &resources.DiskMaxMiB},
	} {
		if !present(object[entry.name]) {
			continue
		}
		value, parseErr := integerField(object, entry.name, false)
		if parseErr != nil {
			return parseErr
		}
		gib := float64(value) / 1024
		*entry.target = &gib
		*entry.mib = &value
	}
	return nil
}

func sandboxTimestamps(object jsonObject, info *SandboxInfo) error {
	// Detail responses always carry the required capacity fields, even zero.
	info.jsonKnown.resources = true
	for _, entry := range []struct {
		name   string
		target *time.Time
		wire   *string
	}{
		{"created_at", &info.CreatedAt, &info.createdAtWire},
		{"updated_at", &info.UpdatedAt, &info.updatedAtWire},
		{"started_at", &info.StartedAt, &info.startedAtWire},
		{"stopped_at", &info.StoppedAt, &info.stoppedAtWire},
		{"last_activity_at", &info.LastActivityAt, nil},
		{"create_timeout_at", &info.CreateTimeoutAt, nil},
		{"spot_evicted_at", &info.SpotEvictedAt, &info.spotEvictedAtWire},
	} {
		value, wire, err := timestampWireField(object, entry.name)
		if err != nil {
			return err
		}
		*entry.target = value
		if entry.wire != nil {
			*entry.wire = wire
		}
	}
	return nil
}

func timestampField(object jsonObject, name string) (time.Time, error) {
	value, _, err := timestampWireField(object, name)
	return value, err
}

func timestampWireField(object jsonObject, name string) (time.Time, string, error) {
	if !present(object[name]) {
		return time.Time{}, "", nil
	}
	value, err := field[string](object, name, true)
	if err != nil {
		return time.Time{}, "", err
	}
	stamp, err := parseTimestamp(value)
	if err != nil {
		return time.Time{}, "", badRequest("response field " + name + " is not RFC 3339")
	}
	return stamp, value, nil
}

func parseTimestamp(value string) (time.Time, error) {
	// time.Parse also accepts single-digit hours, comma fractions and ±24:00.
	if len(value) < 20 || value[13] != ':' || value[16] != ':' || strings.Contains(value, ",") {
		return time.Time{}, badRequest("invalid RFC 3339 timestamp")
	}
	upper := strings.ToUpper(value)
	if !strings.HasSuffix(upper, "Z") {
		zone := upper[len(upper)-6:]
		if zone[1:3] > "23" || zone[4:6] > "59" {
			return time.Time{}, badRequest("invalid RFC 3339 timezone")
		}
	}
	stamp, err := time.Parse(time.RFC3339Nano, upper)
	if err != nil || stamp.Year() < 1 {
		return time.Time{}, badRequest("invalid RFC 3339 timestamp")
	}
	return stamp, nil
}
