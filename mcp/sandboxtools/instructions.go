// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import "strings"

// An instruction sentence is fixed text or a variant selected only by trusted,
// finite inputs. No guest-provided string is interpolated into instructions.
type instructionSentence struct {
	text     string
	selectID func(InstructionInputs) string
	variants map[string]string
}

func (sentence instructionSentence) render(in InstructionInputs) string {
	if sentence.selectID == nil {
		return sentence.text
	}
	return sentence.variants[sentence.selectID(in)]
}

// Instructions renders the sandbox instruction template, omitting unavailable
// capabilities and sentences for facts the server has not confirmed.
func Instructions(in InstructionInputs) string {
	var paragraphs []string
	for _, paragraph := range instructionTemplate {
		var sentences []string
		for _, sentence := range paragraph {
			if text := sentence.render(in); text != "" {
				sentences = append(sentences, text)
			}
		}
		if len(sentences) > 0 {
			paragraphs = append(paragraphs, strings.Join(sentences, " "))
		}
	}
	return strings.Join(paragraphs, "\n\n")
}

func instructionTools(in InstructionInputs) string {
	switch in.Tools {
	case ToolsBoth:
		return "both"
	case ToolsExec:
		return "exec"
	case ToolsFS:
		return "fs"
	case ToolsNone:
		return "none"
	default:
		return "none"
	}
}

func instructionOS(in InstructionInputs) string {
	var os string
	switch in.OS {
	case OSLinux:
		os = "linux"
	case OSWindows:
		os = "windows"
	case OSMacOS:
		os = "macos"
	case OSUnknown:
		return ""
	default:
		return ""
	}
	switch in.Tools {
	case ToolsBoth, ToolsExec:
		return os + "-exec"
	case ToolsFS, ToolsNone:
		return os
	default:
		return os
	}
}

func instructionWorkdir(in InstructionInputs) string {
	if !in.Workdir {
		return ""
	}
	switch in.Tools {
	case ToolsBoth:
		return "both"
	case ToolsExec:
		return "exec"
	case ToolsFS:
		return "fs"
	case ToolsNone:
		return ""
	default:
		return ""
	}
}

func instructionExec(in InstructionInputs) string {
	switch in.Tools {
	case ToolsBoth, ToolsExec:
		return "exec"
	case ToolsFS, ToolsNone:
		return ""
	default:
		return ""
	}
}

func instructionActivity(in InstructionInputs) string {
	if instructionExec(in) == "" {
		return ""
	}
	switch in.Activity {
	case ActivityProcess:
		return "process"
	case ActivityCalls:
		return "calls"
	case ActivityUnknown:
		return "unknown"
	default:
		return "unknown"
	}
}

func instructionLinks(in InstructionInputs) string {
	if !in.Links {
		return ""
	}
	switch in.OS {
	case OSWindows:
		switch in.Tools {
		case ToolsBoth, ToolsFS:
			return "windows"
		case ToolsExec, ToolsNone:
			return "preview"
		default:
			return "preview"
		}
	case OSLinux, OSMacOS, OSUnknown:
		return "all"
	default:
		return "all"
	}
}
