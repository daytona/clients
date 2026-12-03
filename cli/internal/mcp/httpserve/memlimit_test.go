// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"math"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

// cgroupRoot writes files under a fresh root, by path relative to it.
func cgroupRoot(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCgroupMemoryLimit(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  int64
		ok    bool
	}{
		{"v2, own namespace", map[string]string{
			"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "1073741824\n",
		}, 1 << 30, true},
		{"v2, nested path", map[string]string{
			"proc/self/cgroup": "0::/kubepods/pod1/proxy\n",
			"sys/fs/cgroup/kubepods/pod1/proxy/memory.max": "536870912\n",
		}, 512 << 20, true},
		{"v2, path not mounted, namespace root", map[string]string{
			"proc/self/cgroup": "0::/kubepods/pod1/proxy\n", "sys/fs/cgroup/memory.max": "268435456\n",
		}, 256 << 20, true},
		{"v2, a parent's lower limit wins", map[string]string{
			"proc/self/cgroup": "0::/kubepods/pod1/proxy\n",
			"sys/fs/cgroup/kubepods/pod1/proxy/memory.max": "2147483648\n",
			"sys/fs/cgroup/kubepods/pod1/memory.max":       "1073741824\n",
			"sys/fs/cgroup/kubepods/memory.max":            "max\n",
		}, 1 << 30, true},
		{"v2, the own limit is the lowest", map[string]string{
			"proc/self/cgroup": "0::/kubepods/pod1/proxy\n",
			"sys/fs/cgroup/kubepods/pod1/proxy/memory.max": "1073741824\n",
			"sys/fs/cgroup/kubepods/pod1/memory.max":       "2147483648\n",
			"sys/fs/cgroup/kubepods/memory.max":            "68719476736\n",
		}, 1 << 30, true},
		{"v2, no limit below a limited parent", map[string]string{
			"proc/self/cgroup":                         "0::/slice/app.scope\n",
			"sys/fs/cgroup/slice/app.scope/memory.max": "max\n",
			"sys/fs/cgroup/slice/memory.max":           "805306368\n",
		}, 768 << 20, true},
		{"v2, no limit", map[string]string{
			"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "max\n",
		}, 0, false},
		{"v1", map[string]string{
			"proc/self/cgroup": "12:pids:/docker/abc\n11:cpuacct,cpu:/docker/abc\n9:memory:/docker/abc\n",
			"sys/fs/cgroup/memory/docker/abc/memory.limit_in_bytes": "2147483648\n",
			"sys/fs/cgroup/memory/memory.limit_in_bytes":            "9223372036854771712\n",
		}, 2 << 30, true},
		{"v1, no limit", map[string]string{
			"proc/self/cgroup": "9:memory:/\n", "sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n",
		}, 0, false},
		{"hybrid: unified without the memory controller, v1 has it", map[string]string{
			"proc/self/cgroup": "9:memory:/docker/abc\n0::/docker/abc\n",
			"sys/fs/cgroup/memory/docker/abc/memory.limit_in_bytes": "1073741824\n",
		}, 1 << 30, true},
		{"no cgroup file", map[string]string{}, 0, false},
		{"no limit file", map[string]string{"proc/self/cgroup": "0::/\n"}, 0, false},
		{"unreadable value", map[string]string{
			"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "lots\n",
		}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			root := cgroupRoot(t, tc.files)
			// When
			limit, ok := cgroupMemoryLimit(root)
			// Then
			if limit != tc.want || ok != tc.ok {
				t.Fatalf("cgroupMemoryLimit = %d, %v; want %d, %v", limit, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestMemoryReserveLeavesRoomForKernelMemory(t *testing.T) {
	for _, tc := range []struct {
		limit, want int64
	}{
		{512 << 20, 256 << 20},  // at most half the limit
		{1 << 30, 512 << 20},    // the 512 MiB minimum
		{1536 << 20, 512 << 20}, // the minimum, above 15%
		{4 << 30, 644245094},    // 15% above the minimum
	} {
		// When / Then
		if got := memoryReserve(tc.limit); got != tc.want {
			t.Fatalf("memoryReserve(%d MiB) = %d MiB, want %d MiB", tc.limit>>20, got>>20, tc.want>>20)
		}
	}
}

func TestSetMemoryLimit(t *testing.T) {
	previous := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(previous) })
	limited := cgroupRoot(t, map[string]string{"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "1610612736\n"})
	t.Run("from the container's limit", func(t *testing.T) {
		// Given: a 1.5 GiB container.
		t.Setenv("GOMEMLIMIT", "")
		debug.SetMemoryLimit(math.MaxInt64)
		// When
		soft, reserve, source := setMemoryLimit(limited)
		// Then: the limit less a 512 MiB reserve, in force.
		if soft != 1<<30 || reserve != 512<<20 || source != MemoryLimitFromCgroup || debug.SetMemoryLimit(-1) != 1<<30 {
			t.Fatalf("got %d, reserve %d, from %q, in force %d", soft, reserve, source, debug.SetMemoryLimit(-1))
		}
	})
	t.Run("GOMEMLIMIT wins", func(t *testing.T) {
		// Given: the runtime applied GOMEMLIMIT at start.
		t.Setenv("GOMEMLIMIT", "300MiB")
		debug.SetMemoryLimit(300 << 20)
		// When
		soft, _, source := setMemoryLimit(limited)
		// Then: left as it is.
		if soft != 300<<20 || source != MemoryLimitFromEnv || debug.SetMemoryLimit(-1) != 300<<20 {
			t.Fatalf("got %d from %q, in force %d", soft, source, debug.SetMemoryLimit(-1))
		}
	})
	t.Run("no container limit", func(t *testing.T) {
		// Given
		t.Setenv("GOMEMLIMIT", "")
		debug.SetMemoryLimit(math.MaxInt64)
		// When
		soft, _, source := setMemoryLimit(cgroupRoot(t, map[string]string{"proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "max\n"}))
		// Then: no limit set.
		if soft != 0 || source != MemoryLimitNone || debug.SetMemoryLimit(-1) != math.MaxInt64 {
			t.Fatalf("got %d from %q, in force %d", soft, source, debug.SetMemoryLimit(-1))
		}
	})
}

func TestCgroupMemoryLimitFindsMountsInMountinfo(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  int64
		ok    bool
	}{
		{"v2 at a nonstandard mount point", map[string]string{
			"proc/self/cgroup":          "0::/app\n",
			"proc/self/mountinfo":       "30 25 0:26 / /run/cg\\040two rw,nosuid shared:4 - cgroup2 cgroup2 rw,nsdelegate\n",
			"run/cg two/app/memory.max": "805306368\n",
		}, 768 << 20, true},
		{"v1 memory combined with cpu at a nonstandard mount point", map[string]string{
			"proc/self/cgroup":                               "4:cpu,memory:/docker/abc\n",
			"proc/self/mountinfo":                            "31 25 0:27 / /cg/cpu,memory rw shared:5 - cgroup cgroup rw,cpu,memory\n",
			"cg/cpu,memory/docker/abc/memory.limit_in_bytes": "1073741824\n",
		}, 1 << 30, true},
		{"v2 mount rooted at the process's own cgroup", map[string]string{
			"proc/self/cgroup":               "0::/kubepods/pod1/proxy\n",
			"proc/self/mountinfo":            "32 25 0:28 /kubepods/pod1 /sys/fs/cgroup rw - cgroup2 cgroup2 rw\n",
			"sys/fs/cgroup/proxy/memory.max": "536870912\n",
			"sys/fs/cgroup/memory.max":       "1073741824\n",
		}, 512 << 20, true},
		{"v1 mount with an empty source", map[string]string{
			"proc/self/cgroup":                        "9:memory:/docker/abc\n",
			"proc/self/mountinfo":                     "33 25 0:29 / /cg/mem rw shared:6 - cgroup  rw,memory\n",
			"cg/mem/docker/abc/memory.limit_in_bytes": "1073741824\n",
		}, 1 << 30, true},
		{"truncated line", map[string]string{
			"proc/self/cgroup":         "0::/\n",
			"proc/self/mountinfo":      "34 25 0:30 / /x rw - cgroup2\n",
			"sys/fs/cgroup/memory.max": "268435456\n",
		}, 256 << 20, true},
		{"mountinfo without cgroups falls back to the standard path", map[string]string{
			"proc/self/cgroup":         "0::/\n",
			"proc/self/mountinfo":      "20 1 8:1 / / rw - ext4 /dev/sda1 rw\n",
			"sys/fs/cgroup/memory.max": "268435456\n",
		}, 256 << 20, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			root := cgroupRoot(t, tc.files)
			// When
			limit, ok := cgroupMemoryLimit(root)
			// Then
			if limit != tc.want || ok != tc.ok {
				t.Fatalf("cgroupMemoryLimit = %d, %v; want %d, %v", limit, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestSetMemoryLimitReportsGOMEMLIMITOffAsNone(t *testing.T) {
	previous := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(previous) })
	// Given: GOMEMLIMIT=off, which the runtime applies as no limit.
	t.Setenv("GOMEMLIMIT", "off")
	debug.SetMemoryLimit(math.MaxInt64)
	// When
	soft, _, source := setMemoryLimit(cgroupRoot(t, map[string]string{}))
	// Then
	if soft != 0 || source != MemoryLimitFromEnv {
		t.Fatalf("got %d from %q", soft, source)
	}
}
