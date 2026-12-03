// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestJSONScannerEnforcesRawValueBudgets(t *testing.T) {
	for _, limit := range []int{0, 1, 31, 32, 33, 1024, 8 * 1024, 64 * 1024, 96 * 1024} {
		for _, extra := range []int{0, 1} {
			if limit+extra < 2 {
				continue
			}
			t.Run(strconv.Itoa(limit)+"/extra="+strconv.Itoa(extra), func(t *testing.T) {
				// Given
				input := `"` + strings.Repeat("a", limit+extra-2) + `"`
				s := newJSONScanner(strings.NewReader(input))
				// When
				raw, err := s.value(limit)
				// Then
				if extra == 0 {
					require.NoError(t, err)
					require.Len(t, raw, limit)
				} else {
					require.ErrorIs(t, err, errJSONValueLimit)
					require.Nil(t, raw)
				}
				require.LessOrEqual(t, cap(s.raw), limit)
			})
		}
	}
}

func TestJSONScannerCountsEscapesAsRawBytes(t *testing.T) {
	// Given
	s := newJSONScanner(strings.NewReader(`"\u0061"`))
	// When
	_, err := s.value(7)
	// Then
	require.ErrorIs(t, err, errJSONValueLimit)
}

func TestJSONScannerRejectsNonpositiveValueBudget(t *testing.T) {
	for _, limit := range []int{-1, 0} {
		// Given
		s := newJSONScanner(strings.NewReader(`0`))
		// When
		_, err := s.value(limit)
		// Then
		require.ErrorIs(t, err, errJSONValueLimit)
	}
}

func TestJSONScannerEnforcesDepthAcrossStreamingCallbacks(t *testing.T) {
	for _, depth := range []int{1000, 1001} {
		for _, mode := range []string{"value", "skip", "array", "object"} {
			t.Run(mode+"/"+strconv.Itoa(depth), func(t *testing.T) {
				// Given
				input := strings.Repeat("[", depth) + `0` + strings.Repeat("]", depth)
				if mode == "object" {
					input = `{"x":` + input[1:len(input)-1] + `}`
				}
				s := newJSONScanner(strings.NewReader(input))
				// When
				var err error
				switch mode {
				case "value":
					_, err = s.value(8192)
				case "skip":
					err = s.skip()
				case "array":
					err = s.array(s.skip)
				case "object":
					err = s.object(func(string) error { return s.skip() })
				}
				if err == nil {
					err = s.finish()
				}
				// Then
				if depth == 1000 {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, errJSONDepth)
				}
			})
		}
	}
}

func TestJSONScannerEnforcesValueCount(t *testing.T) {
	// The object, its array, 1, {} and "x": five values; member names are not
	// values.
	const fiveValues = `{"a":[1,{}],"b":"x"}`
	for _, tc := range []struct {
		name      string
		input     string
		maxValues int
		err       error
	}{
		{"at the limit", fiveValues, 5, nil},
		{"past the limit", fiveValues, 4, errJSONValueCount},
		{"no limit", `[` + strings.TrimSuffix(strings.Repeat("0,", 20000), ",") + `]`, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given
			s := newJSONScanner(strings.NewReader(tc.input))
			s.maxValues = tc.maxValues
			// When
			_, err := s.value(1 << 20)
			// Then
			if tc.err == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.err)
			}
		})
	}
}

func TestValidateInputBoundsArgumentValues(t *testing.T) {
	// The arguments object, command and env hold three values, and each env
	// entry one more.
	exec := func(entries int) json.RawMessage {
		var b strings.Builder
		b.WriteString(`{"command":"true","env":{`)
		for i := range entries {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `"K%d":""`, i)
		}
		b.WriteString(`}}`)
		return json.RawMessage(b.String())
	}
	// When
	_, atLimit := validateInput("sandbox_exec", exec(inputValueLimit-3))
	_, pastLimit := validateInput("sandbox_exec", exec(inputValueLimit-2))
	// Then
	require.NoError(t, atLimit)
	require.EqualError(t, pastLimit, "BAD_REQUEST: arguments hold more than 16384 JSON values")
}

func TestValidateInputRefusesManyValuesBeforeDecodingThem(t *testing.T) {
	// Given: nearly 4 MiB of arguments made of tiny values, which decoded
	// into maps and slices hold about 75 MiB.
	raw := json.RawMessage(`{"command":[` + strings.TrimSuffix(strings.Repeat("0,", (4<<20-16)/2), ",") + `]}`)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	// When
	_, err := validateInput("sandbox_exec", raw)
	runtime.ReadMemStats(&after)
	// Then: refused after scanning its first values.
	require.Error(t, err)
	require.Less(t, len(err.Error()), 200, "refused by a later check")
	require.Contains(t, err.Error(), "JSON values")
	require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(1<<20))
}

func TestJSONScannerRejectsOversizedMemberNames(t *testing.T) {
	// Given
	s := newJSONScanner(strings.NewReader(`{"` + strings.Repeat("k", 1023) + `":0}`))
	visits := 0
	// When
	err := s.object(func(string) error {
		visits++
		return s.skip()
	})
	// Then
	require.ErrorIs(t, err, errJSONValueLimit)
	require.Zero(t, visits)
	require.LessOrEqual(t, cap(s.raw), 1024)
}

func TestJSONScannerBoundsHostileValueAllocation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		size, limit int
	}{
		{"log frame", 11 * 1024 * 1024, 96 * 1024},
		{"process member", 8 * 1024 * 1024, 64 * 1024},
		{"directory entry", 8 * 1024 * 1024, 8 * 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Given: the hostile input itself is generated with constant memory.
			body := io.MultiReader(strings.NewReader(`"`), &scanRepeatReader{left: tc.size}, strings.NewReader(`"`))
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			// When
			s := newJSONScanner(body)
			_, err := s.value(tc.limit)
			runtime.ReadMemStats(&after)
			// Then
			require.ErrorIs(t, err, errJSONValueLimit)
			require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(512*1024))
			require.LessOrEqual(t, cap(s.raw), tc.limit)
			require.EqualValues(t, tc.limit, s.offset)
		})
	}
}

func TestJSONScannerDiscardedStringsUseConstantMemory(t *testing.T) {
	for _, mode := range []string{"skip", "prefix"} {
		t.Run(mode, func(t *testing.T) {
			// Given
			body := io.MultiReader(strings.NewReader(`"`), &scanRepeatReader{left: 8 * 1024 * 1024}, strings.NewReader(`"`))
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			// When
			s := newJSONScanner(body)
			var prefix string
			var err error
			if mode == "skip" {
				err = s.skip()
			} else {
				prefix, err = s.stringPrefix(200)
			}
			if err == nil {
				err = s.finish()
			}
			runtime.ReadMemStats(&after)
			// Then
			require.NoError(t, err)
			require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(64*1024))
			if mode == "prefix" {
				require.Equal(t, strings.Repeat("x", 200), prefix)
			}
		})
	}
}

func TestJSONScannerKeepsWholeFrameBeforeReaderError(t *testing.T) {
	// Given: models a route reader's body-limit error after a complete frame.
	readErr := errors.New("body limit")
	body := io.MultiReader(strings.NewReader(`[{"data":"ok"}`), scanErrorReader{readErr})
	s := newJSONScanner(body)
	var frames []string
	// When
	err := s.array(func() error {
		raw, err := s.value(8192)
		if err == nil {
			frames = append(frames, string(raw))
		}
		return err
	})
	// Then
	require.ErrorIs(t, err, readErr)
	require.NotErrorIs(t, err, errJSONValueLimit)
	require.Equal(t, []string{`{"data":"ok"}`}, frames)
}

func TestJSONScannerPreservesReaderErrorInsideValue(t *testing.T) {
	// Given
	readErr := errors.New("read interrupted")
	s := newJSONScanner(io.MultiReader(strings.NewReader(`"partial`), scanErrorReader{readErr}))
	// When
	raw, err := s.value(8192)
	// Then
	require.ErrorIs(t, err, readErr)
	require.Nil(t, raw)
}

type scanErrorReader struct{ err error }

func (r scanErrorReader) Read([]byte) (int, error) { return 0, r.err }

type scanRepeatReader struct{ left int }

func (r *scanRepeatReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.left)
	for i := range n {
		p[i] = 'x'
	}
	r.left -= n
	return n, nil
}
