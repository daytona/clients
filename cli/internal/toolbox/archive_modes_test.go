// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

const specialModeBits = os.ModeSetuid | os.ModeSetgid | os.ModeSticky

// tarWithModeField writes one entry whose raw 8-byte mode field is field, the
// way a stream from another tar writer can carry it (Go's writer emits at most
// 7 octal digits).
func tarWithModeField(t *testing.T, name string, typeflag byte, field [8]byte) *bytes.Buffer {
	t.Helper()
	header := &tar.Header{Name: name, Typeflag: typeflag, Mode: 0o644, Format: tar.FormatUSTAR}
	if typeflag == tar.TypeReg {
		header.Size = 1
	}
	stream := writeTar(t, header)
	block := stream.Bytes()[:512]
	copy(block[100:108], field[:])
	copy(block[148:156], "        ")
	var sum int64
	for _, b := range block {
		sum += int64(b)
	}
	copy(block[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return stream
}

func octalModeField(digits string) [8]byte {
	var field [8]byte
	copy(field[:], digits)
	return field
}

func base256ModeField(value int64) [8]byte {
	var field [8]byte
	binary.BigEndian.PutUint64(field[:], uint64(value))
	field[0] |= 0x80
	return field
}

func TestExtractArchive_appliesPermissionBitsOnly(t *testing.T) {
	t.Parallel()

	fields := map[string][8]byte{
		"octal 40000755":  octalModeField("40000755"),
		"octal 20000755":  octalModeField("20000755"),
		"octal 04000755":  octalModeField("04000755"),
		"base-256 1<<23":  base256ModeField(1<<23 | 0o755),
		"octal 64000755":  octalModeField("64000755"),
		"unix 0004755":    octalModeField("0004755\x00"),
		"unix 0006755":    octalModeField("0006755\x00"),
		"octal 07777755":  octalModeField("07777755"),
		"base-256 -1 any": base256ModeField(-1 &^ 0o022),
	}
	for name, field := range fields {
		for kind, typeflag := range map[string]byte{"file": tar.TypeReg, "dir": tar.TypeDir} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()

				// Given an entry whose mode field holds bits above 0777.
				entry := "entry"
				if typeflag == tar.TypeDir {
					entry += "/"
				}
				stream := tarWithModeField(t, entry, typeflag, field)
				read, err := tar.NewReader(bytes.NewReader(stream.Bytes())).Next()
				if err != nil {
					t.Fatalf("read crafted header: %v", err)
				}
				if read.Mode&0o777 != 0o755 {
					t.Fatalf("crafted header mode %o, want low bits 0755", read.Mode)
				}

				// When it is extracted.
				dst := t.TempDir()
				if err := ExtractArchive(stream, dst); err != nil {
					t.Fatal(err)
				}

				// Then only the permission bits apply.
				info, err := os.Lstat(filepath.Join(dst, "entry"))
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode() & specialModeBits; got != 0 {
					t.Fatalf("special bits %v set from mode field %o", got, read.Mode)
				}
				if runtime.GOOS != "windows" && info.Mode().Perm() != 0o755 {
					t.Fatalf("permission bits %o, want 0755", info.Mode().Perm())
				}
			})
		}
	}
}

func TestExtractArchive_keepsOrdinaryPermissionBits(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows keeps only the read-only bit")
	}

	// Given ordinary entries with permission bits 0000-0777.
	dst := t.TempDir()
	stream := writeTar(t,
		&tar.Header{Name: "dir/", Typeflag: tar.TypeDir, Mode: 0o750},
		&tar.Header{Name: "dir/run", Typeflag: tar.TypeReg, Mode: 0o751, Size: 1},
		&tar.Header{Name: "dir/none", Typeflag: tar.TypeReg, Mode: 0o000, Size: 1},
		&tar.Header{Name: "dir/link", Typeflag: tar.TypeSymlink, Linkname: "run"},
	)

	// When extracted.
	if err := ExtractArchive(stream, dst); err != nil {
		t.Fatal(err)
	}

	// Then the recorded bits apply and the relative link is kept.
	for name, want := range map[string]os.FileMode{"dir": 0o750, "dir/run": 0o751, "dir/none": 0o000} {
		info, err := os.Lstat(filepath.Join(dst, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Fatalf("%s: permission bits %o, want %o", name, info.Mode().Perm(), want)
		}
	}
	if target, err := os.Readlink(filepath.Join(dst, "dir", "link")); err != nil || target != "run" {
		t.Fatalf("relative link not kept: %q %v", target, err)
	}
}

func TestUnsafeLinkTarget(t *testing.T) {
	t.Parallel()

	windows := runtime.GOOS == "windows"
	cases := map[string]bool{
		"file":          false,
		"dir/file":      false,
		"./file":        false,
		"..":            true,
		"../x":          true,
		"a/../../x":     true,
		`a\..\x`:        true,
		"/etc/passwd":   !windows, // rooted without a volume: re-rooted inside on Windows
		"C:..":          windows,
		`C:..\x`:        windows,
		"D:x":           windows,
		`C:dir\x`:       windows,
		`C:\Windows`:    windows,
		`\\server\s\x`:  windows,
		"name:with:col": windows,
		`.\C:..`:        windows,
		"./D:x":         windows,
		`\C:..`:         windows,
		"/C:..":         true,
		`.\C:dir\x`:     windows,
		"x:stream":      windows,
	}
	for target, want := range cases {
		if got := unsafeLinkTarget(target); got != want {
			t.Errorf("unsafeLinkTarget(%q) = %v, want %v", target, got, want)
		}
	}
}
