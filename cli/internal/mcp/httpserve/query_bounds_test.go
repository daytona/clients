// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package httpserve

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectionOptionsBoundUntrustedIdentifiersAndErrorText(t *testing.T) {
	for _, field := range []string{"project", "sandbox", strings.Repeat("x", 50000)} {
		t.Run(field[:min(20, len(field))], func(t *testing.T) {
			// Given.
			values := url.Values{field: {strings.Repeat("x", 257)}}
			// When.
			options, err := ParseQuery(values)
			// Then.
			require.Error(t, err)
			require.Equal(t, ConnectionOptions{}, options)
			require.Less(t, len(err.Error()), 256)
		})
	}
}
