// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package server

import (
	"context"
	"log/slog"
	"runtime/debug"
	"strings"
	"time"

	"github.com/daytona/clients/cli/internal/mcp/creds"
	"github.com/daytona/clients/cli/internal/mcp/toolbox"
	"github.com/daytona/clients/cli/internal/mcp/tools"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// New constructs a server for exactly one connection and authorization context.
func New(opts Options) *mcp.Server {
	configError := opts.ConfigurationError
	if opts.Sandbox != "" && opts.APIWrites {
		configError = "api_writes and sandbox cannot be used together"
		if opts.Transport == Stdio {
			configError = "--api-writes and --sandbox cannot be used together"
		}
	}
	if opts.NoAPI && (opts.Sandbox != "" || opts.APIWrites) {
		configError = "api=0 cannot be combined with sandbox or api_writes"
		if opts.Transport == Stdio {
			configError = "--no-api cannot be combined with --sandbox or --api-writes"
		}
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "daytona", Version: opts.Version}, &mcp.ServerOptions{
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.CacheScope, c.TTLMs = "private", 60000
		},
	})
	if opts.State == nil {
		opts.State = sandboxtools.NewState(sandboxtools.StateConfig{})
	}
	// Construction may inspect only the locally configured API's DNS, never a
	// sandbox's toolbox. All toolbox metadata stays within a tool call.
	pool := opts.Pool
	if pool == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		pool = toolbox.NewPool(ctx, toolbox.Config{Stdio: opts.Transport == Stdio, APIURL: opts.APIURL,
			AllowPrivateDial: opts.AllowPrivateDial, Version: opts.Version})
	}
	if opts.Limits == nil {
		opts.Limits = creds.NewCache[string, int64](10000)
	}
	if opts.Catalogs == nil {
		opts.Catalogs = creds.NewCache[string, *workload.CatalogCache](10000)
	}
	if opts.Workdirs == nil {
		opts.Workdirs = creds.NewCache[string, tools.WorkingDirectory](10000)
	}
	runtime := &tools.Runtime{Credentials: opts.Credentials, Pool: pool, State: opts.State,
		APIWrites: opts.APIWrites, NoAPI: opts.NoAPI, Sandbox: opts.Sandbox, HTTP: opts.Transport == HTTP,
		Limits: opts.Limits, Catalogs: opts.Catalogs, Workdirs: opts.Workdirs}
	if opts.Results != nil {
		runtime.HoldResult = func(ctx context.Context, req *mcp.CallToolRequest, result sandboxtools.Result) {
			abandon := opts.Results.Hold(req.ID, result.Release)
			// Modern stdio discards peer-cancelled replies. Use the original
			// request context, never the tool deadline. HTTP can buffer its
			// JSON reply beyond SDK handler completion: only ServeHTTP's
			// owner closes Results there, even on cancellation.
			if opts.Transport == Stdio && req.ProtocolVersion() >= "2026-07-28" {
				context.AfterFunc(ctx, abandon)
			}
		}
	}
	if configError == "" && opts.Credentials == nil {
		configError = "no Daytona credential is configured"
	}
	if configError == "" {
		if err := tools.RegisterProject(s, runtime); err != nil {
			configError = err.Error()
		}
		if err := tools.RegisterSandbox(s, runtime); err != nil {
			configError = err.Error()
		}
		if opts.Sandbox == "" && !opts.NoAPI {
			register := opts.RegisterAPITools
			if register == nil {
				register = RegisterAPITools
			}
			if err := register(s, runtime); err != nil {
				configError = err.Error()
			}
		}
	}
	s.AddReceivingMiddleware(connectionMiddleware(opts, runtime, configError))
	s.AddReceivingMiddleware(Recover)
	return s
}

// logMethod is a request's method as logged: an MCP method name, or "other",
// so nothing else a client sends reaches the log.
func logMethod(method string) string {
	if method == "" || len(method) > 64 || strings.Trim(method, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ/_") != "" {
		return "other"
	}
	return method
}

// Recover answers a request whose handling panicked with a JSON-RPC internal
// error. Requests are handled on the SDK's own goroutines, which nothing else
// recovers, so without it one panic would end the process for every client.
// Add it last, so it is the outermost receiving middleware.
func Recover(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (result mcp.Result, err error) {
		defer func() {
			if recover() != nil {
				// The stack names the code; the panic value is not logged, as
				// it may hold request data.
				slog.ErrorContext(ctx, "mcp request handler panicked", slog.String("method", logMethod(method)),
					slog.String("stack", string(debug.Stack())))
				result, err = nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "internal error"}
			}
		}()
		return next(ctx, method, req)
	}
}
