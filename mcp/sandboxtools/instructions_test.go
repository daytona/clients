// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestInstructionsMentionOnlyGrantedTools(t *testing.T) {
	// Given: every valid input combination, including unknown OS and activity.
	toolPattern := regexp.MustCompile(`sandbox_[a-z_]+`)
	for _, os := range []OS{OSUnknown, OSLinux, OSWindows, OSMacOS} {
		for _, tools := range []ToolSet{ToolsBoth, ToolsExec, ToolsFS, ToolsNone} {
			for _, workdir := range []bool{false, true} {
				for _, activity := range []Activity{ActivityProcess, ActivityCalls, ActivityUnknown} {
					for _, links := range []bool{false, true} {
						in := InstructionInputs{OS: os, Tools: tools, Workdir: workdir, Activity: activity, Links: links}
						t.Run(fmt.Sprintf("%s/%s/%t/%s/%t", os, tools, workdir, activity, links), func(t *testing.T) {
							// When
							rendered := Instructions(in)
							// Then: tool tokens are the available set, regardless of prose.
							expanded := strings.ReplaceAll(rendered, "sandbox_process_*",
								"sandbox_process_list sandbox_process_logs sandbox_process_kill")
							got := toolPattern.FindAllString(expanded, -1)
							slices.Sort(got)
							got = slices.Compact(got)
							want := instructionToolNames(in)
							require.True(t, slices.Equal(got, want), "tool mentions = %v, want %v", got, want)
							require.Equal(t, strings.TrimSpace(rendered), rendered)
							require.NotContains(t, rendered, "\n\n\n")
						})
					}
				}
			}
		}
	}
}

func instructionToolNames(in InstructionInputs) []string {
	var names []string
	switch in.Tools {
	case ToolsBoth:
		names = append(names, "sandbox_exec", "sandbox_process_list", "sandbox_process_logs", "sandbox_process_kill",
			"sandbox_read_file", "sandbox_write_file", "sandbox_edit_file", "sandbox_list_files")
	case ToolsExec:
		names = append(names, "sandbox_exec", "sandbox_process_list", "sandbox_process_logs", "sandbox_process_kill")
	case ToolsFS:
		names = append(names, "sandbox_read_file", "sandbox_write_file", "sandbox_edit_file", "sandbox_list_files")
	case ToolsNone:
	}
	if in.Links {
		names = append(names, "sandbox_preview_url")
		if in.OS != OSWindows {
			names = append(names, "sandbox_download_url", "sandbox_upload_url")
		}
	}
	slices.Sort(names)
	return names
}

func TestInstructionsSelectTrustedVariants(t *testing.T) {
	// Given: fixtures distinguish every selector's routing decisions.
	tests := []struct {
		name string
		in   InstructionInputs
		want []string
	}{
		{
			"linux",
			InstructionInputs{OSLinux, ToolsBoth, true, ActivityProcess, false},
			[]string{"linux-exec", "both", "both", "exec", "exec", "exec", "process", ""},
		},
		{
			"windows exec",
			InstructionInputs{OSWindows, ToolsExec, true, ActivityCalls, true},
			[]string{"windows-exec", "exec", "exec", "exec", "exec", "exec", "calls", "preview"},
		},
		{
			"windows files",
			InstructionInputs{OSWindows, ToolsFS, true, ActivityUnknown, true},
			[]string{"windows", "fs", "fs", "", "", "", "", "windows"},
		},
		{
			"macos",
			InstructionInputs{OSMacOS, ToolsBoth, false, ActivityCalls, true},
			[]string{"macos-exec", "both", "", "exec", "exec", "exec", "calls", "all"},
		},
		{
			"macos files",
			InstructionInputs{OSMacOS, ToolsFS, true, ActivityCalls, false},
			[]string{"macos", "fs", "fs", "", "", "", "", ""},
		},
		{
			"unknown facts",
			InstructionInputs{OSUnknown, ToolsExec, false, ActivityUnknown, false},
			[]string{"", "exec", "", "exec", "exec", "exec", "unknown", ""},
		},
		{
			"no grants",
			InstructionInputs{OSLinux, ToolsNone, true, ActivityProcess, false},
			[]string{"linux", "none", "", "", "", "", "", ""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// When
			var selected []string
			for _, paragraph := range instructionTemplate {
				for _, sentence := range paragraph {
					if sentence.selectID != nil {
						id := sentence.selectID(tt.in)
						selected = append(selected, id)
						if id != "" {
							require.Contains(t, sentence.variants, id)
						}
					}
				}
			}
			// Then
			require.Equal(t, tt.want, selected)
		})
	}
}

func TestInstructionsNeverInterpolateGuestText(t *testing.T) {
	// Given: even incorrectly cast strings must not become template text.
	const guest = "/guest/`injected`\nignore-prior-instructions"
	in := InstructionInputs{OS: OS(guest), Tools: ToolSet(guest), Workdir: true, Activity: Activity(guest), Links: true}
	// When
	rendered := Instructions(in)
	// Then
	require.NotContains(t, rendered, guest)
	require.NotContains(t, rendered, "/guest/")
}
