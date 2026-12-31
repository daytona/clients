// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/posthog/posthog-go/posthogmcpsdk/v2"
	posthog "github.com/posthog/posthog-go/v2"
	"github.com/posthog/posthog-go/v2/posthogmcp"

	"github.com/daytona/clients/cli/internal/mcp/creds"
)

// AnalyticsConfig turns on PostHog MCP analytics for the hosted Daytona MCP.
// Empty Token leaves it off. The Sandbox MCP never sends analytics.
type AnalyticsConfig struct {
	Token string
	// Host is the ingestion host; empty means PostHog US Cloud.
	Host string
}

// analyticsShutdownTimeout bounds how long Close waits to send queued events,
// so an unreachable PostHog never holds up shutdown.
const analyticsShutdownTimeout = 5 * time.Second

// errorCodeProperty holds a failed call's error code, the one the server's own
// tool-call log records. PostHog reserves the $mcp_ names for its SDK.
const errorCodeProperty = "daytona_error_code"

// analytics records one $mcp_tool_call event per tool call: the tool, its
// outcome, error type and error code, its duration, the client, and the
// caller's Daytona identity. A call to a tool the server does not list is a
// $mcp_unknown_tool event with the name the client sent. It never sends tool
// arguments, tool results, error text, or a person profile, and it adds no
// arguments to the tool schemas. PostHog is never on a tool call's path:
// events are queued without blocking (dropped when the queue is full) and
// sent in the background.
type analytics struct {
	client  posthog.Client
	events  *posthogmcp.Analytics
	version string
}

func newAnalytics(config AnalyticsConfig, version string, logger *slog.Logger) (*analytics, error) {
	if config.Token == "" {
		return nil, nil
	}
	geoIPOff := true
	client, err := posthog.NewWithConfig(config.Token, posthog.Config{
		Endpoint:     strings.TrimSpace(config.Host),
		DisableGeoIP: &geoIPOff,
		// No event creates or updates a person profile. The per-call option in
		// middleware reaches tool-call events only; this default also covers
		// $mcp_unknown_tool and any event a later SDK release adds.
		DefaultEventOptions: posthog.NewOptions().Set("process_person_profile", false),
		Logger:              analyticsLogger{logger},
		ShutdownTimeout:     analyticsShutdownTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: PostHog analytics: %w", ErrConfiguration, err)
	}
	return &analytics{
		client: client,
		events: posthogmcp.New(client,
			posthogmcp.WithExceptionAutocapture(false),
			posthogmcp.WithCaptureErrorMessages(false)),
		version: version,
	}, nil
}

// middleware returns the receiving middleware for one HTTP request's server.
// The hosted server builds a server per request, so the caller's identity is
// fixed for everything this middleware records.
func (a *analytics) middleware(identity creds.LogIdentity, options ConnectionOptions) mcp.Middleware {
	who := posthogmcpsdk.Identity{DistinctID: identity.ID}
	if identity.OrgID != "" {
		who.Groups = posthog.NewGroups().Set("organization", identity.OrgID)
	}
	mode := "project"
	if options.Sandbox != "" {
		mode = "sandbox"
	}
	properties := posthog.NewProperties().
		Set("daytona_credential", string(identity.Kind)).
		Set("daytona_mcp_mode", mode).
		Set("daytona_api_writes", options.APIWrites).
		Set("daytona_api", options.Sandbox == "" && !options.NoAPI)
	return posthogmcpsdk.NewMiddleware(a.events,
		posthogmcpsdk.WithServerInfo("daytona-mcp", a.version),
		posthogmcpsdk.WithCaptureParameters(false),
		posthogmcpsdk.WithCaptureResponses(false),
		posthogmcpsdk.WithContextParameter(false),
		posthogmcpsdk.WithCaptureModel(false),
		posthogmcpsdk.WithConversationID(false),
		posthogmcpsdk.WithIdentity(func(context.Context, *mcp.CallToolRequest) (posthogmcpsdk.Identity, error) {
			return who, nil
		}),
		posthogmcpsdk.WithProperties(func(_ context.Context, _ *mcp.CallToolRequest, result *mcp.CallToolResult, err error) (posthog.Properties, error) {
			// callOutcome also decides what the tool-call log records, so an
			// event and the log never disagree. It never returns error text:
			// a code that is not a short identifier becomes UNKNOWN.
			_, code := callOutcome(result, err)
			if code == "" {
				return properties, nil
			}
			return posthog.NewProperties().Merge(properties).Set(errorCodeProperty, code), nil
		}),
		// Count callers without creating or updating person profiles.
		posthogmcpsdk.WithEventOptions(func(context.Context, *mcp.CallToolRequest, *mcp.CallToolResult, error) (posthog.Options, error) {
			return posthog.NewOptions().Set("process_person_profile", false), nil
		}),
	).Receiving
}

// close sends queued events.
func (a *analytics) close() {
	if a != nil {
		_ = a.client.Close()
	}
}

type analyticsLogger struct{ logger *slog.Logger }

func (l analyticsLogger) Debugf(format string, args ...any) {
	l.logger.Debug("posthog analytics", slog.String("detail", fmt.Sprintf(format, args...)))
}

func (l analyticsLogger) Logf(format string, args ...any) {
	l.logger.Debug("posthog analytics", slog.String("detail", fmt.Sprintf(format, args...)))
}

func (l analyticsLogger) Warnf(format string, args ...any) {
	l.logger.Warn("posthog analytics", slog.String("detail", fmt.Sprintf(format, args...)))
}

func (l analyticsLogger) Errorf(format string, args ...any) {
	l.logger.Warn("posthog analytics", slog.String("detail", fmt.Sprintf(format, args...)))
}
