// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/daytona/clients/cli/internal/api"
	"github.com/daytona/clients/cli/internal/mcp/creds"
)

// refusedCredentials is a hosted connection whose credential exchange the
// platform refused.
type refusedCredentials struct{ err error }

func (c refusedCredentials) API(context.Context) (*api.Client, error) { return nil, c.err }
func (c refusedCredentials) APIForRegion(context.Context, string) (*api.Client, error) {
	return nil, c.err
}
func (c refusedCredentials) Sandbox(context.Context, string) (creds.SandboxAccess, error) {
	return creds.SandboxAccess{}, c.err
}
func (refusedCredentials) InvalidateAPI(string)             {}
func (refusedCredentials) InvalidateSandbox(string, string) {}
func (refusedCredentials) ForgetSandbox(string)             {}
func (refusedCredentials) Project() creds.Project           { return creds.Project{} }
func (refusedCredentials) Kind() creds.Kind                 { return creds.KindOAuth }

func TestOneSandboxRefusedExchangeIsNotBlamedOnTheProject(t *testing.T) {
	// Given: a one-sandbox connection whose credential exchange was refused.
	refusal := &creds.ExchangeRefusal{Err: &api.APIError{Status: http.StatusForbidden, Code: "FORBIDDEN",
		Message: "Reconnect it in your MCP client and approve the requested access.", Source: "API"}}
	releases := &ResultReleases{}
	defer releases.Close()
	s := New(Options{Credentials: refusedCredentials{err: refusal}, Transport: HTTP, Sandbox: "s1", Results: releases})
	st, ct := mcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), st, nil)
	require.NoError(t, err)
	defer ss.Close()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	// When.
	_, err = client.Connect(t.Context(), ct, nil)
	// Then: the platform's remedy, without the project hint.
	var rpc *jsonrpc.Error
	require.ErrorAs(t, err, &rpc)
	require.Contains(t, rpc.Message, "approve the requested access")
	require.NotContains(t, rpc.Message, "project=")
	require.NotContains(t, rpc.Message, "another project")
}
