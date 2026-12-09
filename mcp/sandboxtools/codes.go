// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

// ConfigurationErrorCode is outside JSON-RPC's reserved error range.
const ConfigurationErrorCode = -31001

// CodeDescription documents a stable tool error code.
type CodeDescription struct {
	Code        string `json:"code"`
	Description string `json:"description"`
}

// JSONRPCErrorDescription documents an application JSON-RPC error.
type JSONRPCErrorDescription struct {
	Code        int    `json:"code"`
	Description string `json:"description"`
}

// ErrorCodes returns the server-determined codes in the shared tool contract.
// Guest codes are open vocabulary and never promoted into trusted result meta.
func ErrorCodes() []CodeDescription {
	return []CodeDescription{
		{"BAD_REQUEST", "Arguments do not satisfy the tool contract."},
		{"UNAUTHORIZED", "The credential was rejected; mint a new sandbox token."},
		{"FORBIDDEN", "The credential does not grant the required operation."},
		{"NOT_FOUND", "The sandbox or requested resource was not found."},
		{"SANDBOX_NOT_RUNNING", "The sandbox owner must resume or recreate the sandbox."},
		{"SANDBOX_START_FAILED", "The sandbox failed to start."},
		{"SANDBOX_WAKING", "The sandbox is starting; call the tool again."},
		{"SERVICE_UNAVAILABLE", "Daytona is busy; retry shortly."},
		{"BAD_GATEWAY", "The daemon could not be reached; delivery may be unknown."},
		{"CONNECTION_FAILED", "The daemon connection failed; delivery may be unknown."},
		{"RATE_LIMITED", "Daytona is busy; retry after the indicated delay."},
		{"OVERLOADED", "Daytona is busy; retry shortly."},
		{"LIMIT_EXCEEDED", "A platform limit was reached."},
		{"IMAGE_TOO_LARGE", "The image exceeds the platform's size limit."},
		{"REQUEST_TIMEOUT", "The call deadline was reached."},
		{"REQUEST_CANCELLED", "The caller cancelled the request."},
		{"BINARY_FILE", "The file is not supported text or an image within the size limit."},
		{"PAYLOAD_TOO_LARGE", "A request, response or result exceeds its bounded size."},
		{"INVALID_RESPONSE", "The daemon returned malformed or unsupported data."},
		{"OLDER_DAEMON", "The sandbox daemon does not serve a required route."},
		{"INTERNAL_SERVER_ERROR", "The server could not complete the tool call."},
	}
}

// JSONRPCErrors returns configuration errors outside the protocol's reserved range.
func JSONRPCErrors() []JSONRPCErrorDescription {
	return []JSONRPCErrorDescription{{ConfigurationErrorCode, "The requested MCP server configuration is invalid."}}
}
