// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"net/http"
	"time"
)

// MCPEndpointOptions selects the lifetime of a Sandbox MCP credential.
type MCPEndpointOptions struct {
	// TTL is a whole-second lifetime of at most one hour. Zero uses the
	// deployment's default (one hour in production); negative, fractional
	// and longer lifetimes return ErrBadRequest. Ask for a new endpoint
	// before expiry for longer runs.
	TTL time.Duration
}

// MCPEndpoint contains the connection details for one sandbox's MCP server.
// String and GoString omit credentials; Headers must not be logged or shared.
type MCPEndpoint struct {
	// URL is the sandbox-scoped Streamable HTTP endpoint.
	URL string
	// Headers contains the sensitive Authorization bearer header.
	Headers http.Header
	// ExpiresAt is the delegated credential's expiration timestamp.
	ExpiresAt time.Time
	// RecommendedTimeout is the MCP client's recommended per-call ceiling.
	RecommendedTimeout time.Duration
}

// String returns a credential-free endpoint description.
func (e MCPEndpoint) String() string {
	return "daytona.MCPEndpoint(expires=" + e.ExpiresAt.Format(time.RFC3339Nano) + ")"
}

// GoString returns a credential-free endpoint description.
func (e MCPEndpoint) GoString() string { return e.String() }

// MCPEndpoint mints a credential for the Sandbox MCP's eight process and file
// tools, granting only toolbox:exec and toolbox:fs, with no preview ports.
// Token operations decide which tools the agent sees: toolbox:exec grants the
// four process tools, and toolbox:fs grants the four file tools.
// It leaves this handle's authentication unchanged. Nil options or a zero
// TTL use the deployment default; other TTLs must be whole seconds in
// (0, 3600]. Invalid TTLs return ErrBadRequest before I/O.
//
// The regional toolbox proxy must run a platform release serving /mcp and have
// it enabled; older or disabled deployments return 403 or 404. This method
// mints a token, not a connection, and does not probe availability. Tokens
// cannot renew themselves or resume a paused sandbox. Call MCPEndpoint again
// before ExpiresAt for longer runs, and resume with your own credential first.
//
// Configure the MCP client with RecommendedTimeout (660 seconds) and an
// explicit approval policy for sandbox_exec, sandbox_process_kill,
// sandbox_write_file and sandbox_edit_file; annotations do not enforce approval.
func (s *Sandbox) MCPEndpoint(ctx context.Context, opts *MCPEndpointOptions) (*MCPEndpoint, error) {
	options := MCPEndpointOptions{}
	if opts != nil {
		options = *opts
	}
	if options.TTL < 0 || options.TTL%time.Second != 0 || options.TTL > time.Hour {
		return nil, badRequest("TTL must be whole seconds, at most 3600 seconds (one hour); " +
			"ask for a new endpoint before expiry for a longer run; zero uses the deployment default")
	}
	scoped, err := s.toolbox().scoped()
	if err != nil {
		return nil, err
	}
	token, err := s.CreateAccessToken(ctx, &CreateAccessTokenOptions{
		Operations: []string{"toolbox:exec", "toolbox:fs"},
		Ports:      []int{},
		TTL:        options.TTL,
	})
	if err != nil {
		return nil, err
	}
	return &MCPEndpoint{
		URL:                scoped.baseURL + "/mcp",
		Headers:            http.Header{"Authorization": {"Bearer " + token.AccessToken}},
		ExpiresAt:          token.ExpiresAt,
		RecommendedTimeout: 660 * time.Second,
	}, nil
}
