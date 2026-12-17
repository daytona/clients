// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

// Package server constructs the Daytona MCP for one connection.
package server

import (
	"net/netip"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/toolbox"
	"github.com/daytona/clients/cli/internal/mcp/tools"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type Transport string

const (
	Stdio Transport = "stdio"
	HTTP  Transport = "http"
)

// Options is the immutable configuration of one authenticated connection.
// State is process-wide; credentials and project are connection-scoped.
type Options struct {
	Credentials creds.Credentials
	Project     creds.Project
	APIWrites   bool
	// NoAPI lists none of the API tools, and instructions that do not
	// mention them.
	NoAPI     bool
	Sandbox   string
	Transport Transport
	State     *sandboxtools.State
	// Results is required for a working server. Stdio uses Results.IOTransport;
	// HTTP closes it after the request's ServeHTTP returns.
	Results *ResultReleases
	// HTTP front ends provide process-wide resources; none contains a bearer.
	Pool             *toolbox.Pool
	Limits           *creds.Cache[string, int64]
	Catalogs         *creds.Cache[string, *workload.CatalogCache]
	Workdirs         *creds.Cache[string, tools.WorkingDirectory]
	AllowPrivateDial []netip.Prefix
	APIURL           string
	Version          string
	ClientName       string
	ClientVersion    string
	UserAgent        string
	// ConfigurationError produces application error -31001 on every request.
	ConfigurationError string
	// RegisterAPITools adapts apitools.Register to the connection's Runtime.
	// It is unused in one-sandbox mode, which never offers project API tools,
	// and with NoAPI.
	RegisterAPITools func(*mcp.Server, *tools.Runtime) error
}
