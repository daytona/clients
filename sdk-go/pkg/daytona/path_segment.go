// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/daytona/clients/sdk-go/pkg/errors"
)

// pathSegment encodes an id for a hand-built toolbox URL as exactly one path
// segment: `/`, `?`, `#`, `%` and every other reserved byte are
// percent-encoded, so the id cannot add segments, a query or a fragment. An
// id that is empty or whitespace only, is "." or ".." (URL resolution would
// drop or collapse it) or is not valid UTF-8 is rejected with a 400-class
// error (errors.ErrBadRequest) before any request is made.
func pathSegment(value, name string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", errors.NewDaytonaError(fmt.Sprintf("%s must be a non-empty string", name), http.StatusBadRequest, nil)
	}
	if value == "." || value == ".." {
		return "", errors.NewDaytonaError(fmt.Sprintf("%s must not be '.' or '..'", name), http.StatusBadRequest, nil)
	}
	if !utf8.ValidString(value) {
		return "", errors.NewDaytonaError(fmt.Sprintf("%s must be valid UTF-8", name), http.StatusBadRequest, nil)
	}
	return url.PathEscape(value), nil
}
