// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"fmt"
	"strings"

	toolboxclient "github.com/daytona/clients/cli/internal/toolbox"
	"github.com/spf13/cobra"
)

// toolboxOperations are the operations of the sandbox access token each
// toolbox command mints, keyed by its command path below the root
// (`sandbox cp -r` is the recursive copy). Every toolbox client is built
// from one of these keys (scopedToolboxClient), so a command reaches the
// toolbox with the operations listed for it here and nothing else; a test
// runs every entry and pins its list.
var toolboxOperations = map[string][]string{
	// Processes and sessions.
	"sandbox exec":             execOperations,
	"sandbox process list":     execOperations,
	"sandbox process get":      execOperations,
	"sandbox process wait":     execOperations,
	"sandbox process signal":   execOperations,
	"sandbox process kill":     execOperations,
	"sandbox process kill-all": execOperations,
	"sandbox process attach":   execOperations,
	"sandbox process logs":     execOperations,
	"sandbox session create":   execOperations,
	"sandbox session list":     execOperations,
	"sandbox session get":      execOperations,
	"sandbox session run":      execOperations,
	"sandbox session start":    execOperations,
	"sandbox session commands": execOperations,
	"sandbox session delete":   execOperations,
	// A file copy only looks the remote path up; a recursive copy runs tar
	// in the sandbox. The file itself moves over a pre-signed URL, which
	// carries no token, and a copy that makes no toolbox request mints none.
	"sandbox cp":    {toolboxclient.OperationFS},
	"sandbox cp -r": execOperations,
	// The port routes and GET /version are metadata routes: a token that
	// grants no operation reaches them.
	"sandbox port list":   {},
	"sandbox port in-use": {},
	"sandbox restart":     {},
	// The Docker status route belongs to no narrower operation, so it takes
	// the toolbox-wide one.
	"sandbox docker status": {toolboxclient.OperationToolbox},
}

// execOperations grant processes and sessions.
var execOperations = []string{toolboxclient.OperationExec}

// toolboxCommandKey is cmd's key in toolboxOperations: its command path
// below the root.
func toolboxCommandKey(cmd *cobra.Command) string {
	return strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
}

// cpCommandKey is the toolboxOperations key of `sandbox cp`, recursive or not.
func cpCommandKey(cmd *cobra.Command, recursive bool) string {
	if recursive {
		return toolboxCommandKey(cmd) + " -r"
	}
	return toolboxCommandKey(cmd)
}

// toolboxOperationsFor returns the operations listed for command. A command
// that is not listed is a programming error: it fails instead of minting a
// token with operations nobody chose.
func toolboxOperationsFor(command string) ([]string, error) {
	operations, ok := toolboxOperations[command]
	if !ok {
		return nil, fmt.Errorf("internal error: no sandbox access token operations are listed for %q", command)
	}
	return append([]string{}, operations...), nil
}
