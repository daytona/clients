// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package regions

import (
	"net/http"
	"strings"

	gen "github.com/daytona/clients/cli/gen/api"
)

// Selected is region as given, or "" when it selects the default region, as
// the API reads it: a blank value, or "local" in any letter case.
func Selected(region string) string {
	if normalize(region) == "" {
		return ""
	}
	return region
}

// Same reports whether the API reads two region selectors as one region.
func Same(a, b string) bool {
	return normalize(a) == normalize(b)
}

func normalize(region string) string {
	region = strings.TrimSpace(region)
	if strings.EqualFold(region, "local") {
		return ""
	}
	return region
}

// BuilderSandbox is the wire form of the region an image is made in, nil for
// "" (see Selected).
func BuilderSandbox(region string) *gen.BuilderSandbox {
	if region == "" {
		return nil
	}
	return &gen.BuilderSandbox{RegionId: &region}
}

// DeprecatedHeader names the deprecated region inputs a request's caller used
// ("none" for an image made without one), so the API can count their use.
func DeprecatedHeader(inputs string) http.Header {
	return http.Header{"X-Daytona-Deprecated": {inputs}}
}
