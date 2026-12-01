// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package toolbox

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/daytona/clients/cli/internal/api"
)

func hintFor(status int, env daemonErrorEnvelope) string {
	switch status {
	case http.StatusUnauthorized:
		return "the toolbox refused the sandbox access token or pre-signed URL — retry; check that the sandbox is running"
	case http.StatusForbidden:
		if env.Code == api.CodeFileAccessDenied {
			// File routes run as the sandbox user; the credential was accepted.
			return "the sandbox user cannot access that path — use a path that user can access, or change its permissions inside the sandbox"
		}
		return "this credential is not allowed to do that on the sandbox"
	case http.StatusNotFound:
		return "check the sandbox id, process id, or file path"
	case http.StatusConflict:
		switch env.Code {
		case api.CodeSandboxStartFailed:
			return "the sandbox could not start — inspect `daytona sandbox get <id>` and retry `daytona sandbox start <id>`"
		case api.CodeSandboxNotRunning:
			return "the sandbox is not running — start the sandbox and retry"
		case api.CodeCursorExpired:
			if env.FirstAvailableCursor != nil && strings.TrimSpace(*env.FirstAvailableCursor) != "" {
				return fmt.Sprintf("the requested log cursor expired — resume from cursor %s", *env.FirstAvailableCursor)
			}
			return "the requested log cursor expired — restart from the earliest retained output"
		}
		return "the sandbox or process is not in a state that allows that operation"
	case http.StatusServiceUnavailable:
		if env.Code == api.CodeSandboxWaking {
			return "the sandbox is waking — retry the same request shortly"
		}
	}
	return ""
}
