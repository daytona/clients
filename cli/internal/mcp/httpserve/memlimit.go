// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

// The server sets Go's soft memory limit below its container's memory limit.
// A burst of requests makes garbage beside its live heap, and with GOGC alone
// the heap grows to twice what was live at the last collection, past a
// container limit the live heap itself fits under.
//
// The soft limit covers only memory the Go runtime manages. The container's
// limit also counts kernel memory, most likely socket buffers and slab for the
// server's connections. The reserve keeps room for it: 512 MiB or 15% of the
// limit, whichever is larger, and at most half the limit. An operator whose
// server holds more sets GOMEMLIMIT, which the server leaves as it is.
const (
	memoryReserveMinimum = 512 << 20
	memoryReserveShare   = 0.15
)

// Sources of the soft memory limit, for the log.
const (
	MemoryLimitFromEnv    = "GOMEMLIMIT"
	MemoryLimitFromCgroup = "container memory limit"
	MemoryLimitNone       = "none: no container memory limit"
)

// SetMemoryLimit sets the soft memory limit for a long-running server process.
// It returns the soft limit in force (0 for none), the reserve it left, and
// where the limit came from.
func SetMemoryLimit() (soft, reserve int64, source string) {
	return setMemoryLimit("/")
}

// memoryReserve is the part of a container memory limit left for memory the
// Go runtime does not manage.
func memoryReserve(limit int64) int64 {
	return min(max(int64(float64(limit)*memoryReserveShare), memoryReserveMinimum), limit/2)
}

// setMemoryLimit sets the soft limit to the memory limit of the cgroup the
// process runs in, less memoryReserve, unless GOMEMLIMIT sets one (the
// runtime has applied it already) or the cgroup has none. root is "/" outside
// tests.
func setMemoryLimit(root string) (soft, reserve int64, source string) {
	if os.Getenv("GOMEMLIMIT") != "" {
		return debug.SetMemoryLimit(-1), 0, MemoryLimitFromEnv
	}
	limit, ok := cgroupMemoryLimit(root)
	if !ok {
		return 0, 0, MemoryLimitNone
	}
	reserve = memoryReserve(limit)
	debug.SetMemoryLimit(limit - reserve)
	return limit - reserve, reserve, MemoryLimitFromCgroup
}

// cgroupMemoryLimit reads the memory limit in force for the process: the
// lowest of cgroup v2's memory.max, else cgroup v1's memory.limit_in_bytes,
// on its own cgroup and every ancestor the mount shows (in a container with
// its own cgroup namespace, the mount's root is its own cgroup). Outside
// Linux there is no /proc/self/cgroup, and no limit.
func cgroupMemoryLimit(root string) (int64, bool) {
	unified, v1, found := ownCgroups(filepath.Join(root, "proc/self/cgroup"))
	if !found {
		return 0, false
	}
	if unified != "" {
		if limit, ok := lowestLimit(filepath.Join(root, "sys/fs/cgroup"), unified, "memory.max"); ok {
			return limit, true
		}
	}
	if v1 != "" {
		return lowestLimit(filepath.Join(root, "sys/fs/cgroup/memory"), v1, "memory.limit_in_bytes")
	}
	return 0, false
}

// lowestLimit reads file in the cgroup at cgroup under mount and in each of
// its ancestors up to the mount's root, and returns the lowest limit found.
// Levels without the file, with "max", with cgroup v1's page-rounded "no
// limit" or with an unreadable value set none.
func lowestLimit(mount, cgroup, file string) (int64, bool) {
	lowest, found := int64(0), false
	for dir := path.Clean("/" + cgroup); ; dir = path.Dir(dir) {
		data, err := os.ReadFile(filepath.Join(mount, dir, file))
		if err == nil {
			limit, parseErr := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
			if parseErr == nil && limit > 0 && limit < 1<<62 && (!found || limit < lowest) {
				lowest, found = limit, true
			}
		}
		if dir == "/" {
			return lowest, found
		}
	}
}

// ownCgroups reads /proc/self/cgroup: the cgroup v2 path (hierarchy 0, no
// controllers) and the cgroup v1 path of the memory controller.
func ownCgroups(name string) (unified, v1 string, found bool) {
	file, err := os.Open(name)
	if err != nil {
		return "", "", false
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		parts := strings.SplitN(lines.Text(), ":", 3)
		if len(parts) != 3 {
			continue
		}
		switch {
		case parts[0] == "0" && parts[1] == "":
			unified, found = parts[2], true
		case slices.Contains(strings.Split(parts[1], ","), "memory"):
			v1, found = parts[2], true
		}
	}
	return unified, v1, found
}
