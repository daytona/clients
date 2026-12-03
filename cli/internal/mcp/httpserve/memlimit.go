// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"bufio"
	"math"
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
		soft = debug.SetMemoryLimit(-1)
		if soft == math.MaxInt64 { // GOMEMLIMIT=off
			soft = 0
		}
		return soft, 0, MemoryLimitFromEnv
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
// its own cgroup namespace, the mount's root is its own cgroup). The mounts
// come from /proc/self/mountinfo, so a nonstandard mount point is found;
// without it, the standard /sys/fs/cgroup paths are used.
func cgroupMemoryLimit(root string) (int64, bool) {
	unified, v1, found := ownCgroups(filepath.Join(root, "proc/self/cgroup"))
	if !found {
		return 0, false
	}
	mounts := cgroupMounts(filepath.Join(root, "proc/self/mountinfo"))
	if unified != "" {
		for _, mount := range append(mounts.unified, cgroupMount{dir: "/sys/fs/cgroup", root: "/"}) {
			if limit, ok := lowestLimit(filepath.Join(root, mount.dir), mount.relative(unified), "memory.max"); ok {
				return limit, true
			}
		}
	}
	if v1 != "" {
		for _, mount := range append(mounts.memory, cgroupMount{dir: "/sys/fs/cgroup/memory", root: "/"}) {
			if limit, ok := lowestLimit(filepath.Join(root, mount.dir), mount.relative(v1), "memory.limit_in_bytes"); ok {
				return limit, true
			}
		}
	}
	return 0, false
}

// cgroupMount is a cgroup filesystem mounted at dir, showing the hierarchy
// from root down.
type cgroupMount struct{ dir, root string }

// relative is the path under the mount of the cgroup at cgroup in the
// hierarchy. A cgroup outside the mount's root resolves to the mount itself,
// as in a container whose cgroup namespace makes its own cgroup "/".
func (m cgroupMount) relative(cgroup string) string {
	full, mountRoot := path.Clean("/"+cgroup), path.Clean("/"+m.root)
	switch {
	case mountRoot == "/":
		return full
	case full == mountRoot:
		return "/"
	case strings.HasPrefix(full, mountRoot+"/"):
		return strings.TrimPrefix(full, mountRoot)
	default:
		return "/"
	}
}

// cgroupMounts lists the cgroup v2 mounts and the cgroup v1 mounts that carry
// the memory controller, from /proc/self/mountinfo.
func cgroupMounts(name string) (mounts struct{ unified, memory []cgroupMount }) {
	file, err := os.Open(name)
	if err != nil {
		return mounts
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		// ID parent major:minor root mount-point options [optional...] - type source super-options
		// The kernel separates fields with single spaces, and an empty source
		// leaves an empty field, which strings.Fields would drop.
		fields := strings.Split(lines.Text(), " ")
		separator := slices.Index(fields, "-")
		if separator < 6 || separator+3 >= len(fields) {
			continue
		}
		mount := cgroupMount{dir: unescapeMountPath(fields[4]), root: unescapeMountPath(fields[3])}
		switch fields[separator+1] {
		case "cgroup2":
			mounts.unified = append(mounts.unified, mount)
		case "cgroup":
			if slices.Contains(strings.Split(fields[separator+3], ","), "memory") {
				mounts.memory = append(mounts.memory, mount)
			}
		}
	}
	return mounts
}

// unescapeMountPath undoes mountinfo's octal escapes (\040 for a space).
func unescapeMountPath(field string) string {
	var out strings.Builder
	for i := 0; i < len(field); i++ {
		if field[i] == '\\' && i+3 < len(field) {
			if value, err := strconv.ParseUint(field[i+1:i+4], 8, 8); err == nil {
				out.WriteByte(byte(value))
				i += 3
				continue
			}
		}
		out.WriteByte(field[i])
	}
	return out.String()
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
