// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package api

import (
	"context"
	"net/http"
)

// RequestIdentity attributes nested credential-resolution requests without
// changing shared clients or replacing the caller's authentication hooks.
// Values are trusted header-safe attribution, never inbound headers verbatim.
type RequestIdentity struct{ Source, Version, UserAgent string }

type requestIdentityKey struct{}

func WithRequestIdentity(ctx context.Context, identity RequestIdentity) context.Context {
	return context.WithValue(ctx, requestIdentityKey{}, identity)
}

func applyRequestIdentity(req *http.Request) {
	if identity, ok := req.Context().Value(requestIdentityKey{}).(RequestIdentity); ok {
		req.Header.Set("X-Daytona-Source", identity.Source)
		req.Header.Set("X-Daytona-SDK-Version", identity.Version)
		req.Header.Set("User-Agent", identity.UserAgent)
	}
}
