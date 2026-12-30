// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package regions

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSelected_keepsARegionAndDropsTheDefault(t *testing.T) {
	for given, sent := range map[string]string{
		"":        `null`,
		" \t ":    `null`,
		"local":   `null`,
		" LOCAL ": `null`,
		"eu":      `{"region_id":"eu"}`,
		" eu ":    `{"region_id":" eu "}`,
	} {
		body, err := json.Marshal(BuilderSandbox(Selected(given)))
		require.NoError(t, err)
		require.JSONEq(t, sent, string(body), "region %q", given)
	}
}
