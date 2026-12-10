// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"net/http"
	"testing"

	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/stretchr/testify/require"
)

func TestReservationUpdate_refusesChargesWhenConsentMissing(t *testing.T) {
	for _, setting := range []string{"--auto-renew=true", "--auto-renew-when-empty=true"} {
		_, _, err := runCLI(t, []string{"reservation", "update", "region-a:res-1", setting}, nil)
		require.Equal(t, cerr.ExitUsage, cerr.ExitCode(err))
	}
}

func TestReservationUpdate_sendsRequestWhenConsentSatisfied(t *testing.T) {
	for _, value := range []string{"true", "false"} {
		t.Run(value, func(t *testing.T) {
			// Given
			args := []string{"reservation", "update", "region-a:res-1", "--auto-renew=" + value}
			if value == "true" {
				args = append(args, "--yes")
			}
			// When
			_, _, err := runCLI(t, args, []expectedRequest{{
				method: http.MethodPatch, path: "/reservations/region-a:res-1", status: 200,
				bodyJSON: `{"auto_renew":` + value + `}`, response: macReservationFixture(`"m4-10c-16g"`, m4Capacity),
			}})
			// Then
			require.NoError(t, err)
		})
	}
}

func TestReservationUpdate_sendsOnlyTheSelectedSettings(t *testing.T) {
	for _, tc := range []struct {
		flags []string
		body  string
	}{
		{[]string{"--auto-renew-when-empty=false"}, `{"auto_renew_when_empty":false}`},
		{[]string{"--auto-renew-when-empty=true", "--yes"}, `{"auto_renew_when_empty":true}`},
		{[]string{"--auto-renew=false", "--auto-renew-when-empty=false"}, `{"auto_renew":false,"auto_renew_when_empty":false}`},
	} {
		_, _, err := runCLI(t, append([]string{"reservation", "update", "region-a:res-1"}, tc.flags...), []expectedRequest{{
			method: http.MethodPatch, path: "/reservations/region-a:res-1", status: 200,
			bodyJSON: tc.body, response: macReservationFixture(`"m4-10c-16g"`, m4Capacity),
		}})
		require.NoError(t, err)
	}
}
