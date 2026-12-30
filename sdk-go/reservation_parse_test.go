// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	wire "go.daytona.com/sdk/v2/internal/gen/api"
)

func TestReservationsRejectMalformedFields(t *testing.T) {
	optional := map[string]bool{
		"model": true, "capacity": true, "end_reason": true, "renewal_error": true,
		"activated_at": true, "pending_mac_started_at": true, "period_started_at": true,
		"period_end": true, "reissued_at": true, "ended_at": true, "future_field": true,
		"auto_renew_when_empty": true, "term_days": true, "software": true,
	}
	for name := range reservationFixture() {
		if name == "future_field" {
			continue
		}
		for _, mutation := range []string{"type", "missing", "null"} {
			if optional[name] && mutation != "type" {
				continue
			}
			t.Run(name+"/"+mutation, func(t *testing.T) {
				// Given
				fixture := reservationFixture()
				switch mutation {
				case "type":
					fixture[name] = []any{}
				case "missing":
					delete(fixture, name)
				case "null":
					fixture[name] = nil
				}
				fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
				client := newTestClient(t, fake.Server)
				// When
				_, err := client.Reservations().Get(t.Context(), "id")
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
				var sdkErr *Error
				require.ErrorAs(t, err, &sdkErr)
				require.Equal(t, SourceSDK, sdkErr.Source)
			})
		}
	}
}

func TestReservationsOptionalFields(t *testing.T) {
	for _, null := range []bool{true, false} {
		t.Run(map[bool]string{true: "null", false: "omitted"}[null], func(t *testing.T) {
			// Given
			fixture := reservationFixture()
			for _, name := range []string{
				"model", "capacity", "end_reason", "renewal_error", "activated_at",
				"pending_mac_started_at", "period_started_at", "period_end", "reissued_at", "ended_at",
				"auto_renew_when_empty", "term_days", "software",
			} {
				delete(fixture, name)
				if null {
					fixture[name] = nil
				}
			}
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
			client := newTestClient(t, fake.Server)
			// When
			got, err := client.Reservations().Get(t.Context(), "id")
			// Then
			require.NoError(t, err)
			expected := expectedReservation()
			expected.Model, expected.RenewalError, expected.RawEndReason, expected.EndReason = "", "", "", ""
			expected.Capacity = nil
			expected.AutoRenewWhenEmpty = nil
			expected.TermDays = 0
			expected.Software = nil
			expected.ActivatedAt, expected.PendingMacStartedAt, expected.PeriodStartedAt = time.Time{}, time.Time{}, time.Time{}
			expected.PeriodEnd, expected.ReissuedAt, expected.EndedAt = time.Time{}, time.Time{}, time.Time{}
			require.Equal(t, expected, *got)
		})
	}
}

func TestReservationsUnknownEnums(t *testing.T) {
	// Given
	fixture := reservationFixture()
	fixture["status"], fixture["origin"], fixture["end_reason"] = "next_status", "next_origin", "next_reason"
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
	client := newTestClient(t, fake.Server)
	// When
	got, err := client.Reservations().Get(t.Context(), "id")
	// Then
	require.NoError(t, err)
	require.Equal(t, MacReservationStatusUnknown, got.Status)
	require.Equal(t, "next_status", got.RawStatus)
	require.Equal(t, MacReservationOriginUnknown, got.Origin)
	require.Equal(t, "next_origin", got.RawOrigin)
	require.Equal(t, MacReservationEndReasonUnknown, got.EndReason)
	require.Equal(t, "next_reason", got.RawEndReason)
}

func TestReservationsKnownEnums(t *testing.T) {
	for _, value := range []string{"pending_charge", "pending_mac", "active", "ending", "released", "failed"} {
		t.Run("status/"+value, func(t *testing.T) {
			// Given
			fixture := reservationFixture()
			fixture["status"] = value
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
			client := newTestClient(t, fake.Server)
			// When
			got, err := client.Reservations().Get(t.Context(), "id")
			// Then
			require.NoError(t, err)
			require.Equal(t, MacReservationStatus(value), got.Status)
			require.Equal(t, value, got.RawStatus)
		})
	}
	for _, value := range []string{"expired", "released", "charge_failed", "not_accepted", "reissued", "operator"} {
		t.Run("end_reason/"+value, func(t *testing.T) {
			// Given
			fixture := reservationFixture()
			fixture["end_reason"], fixture["origin"] = value, "explicit"
			fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
			client := newTestClient(t, fake.Server)
			// When
			got, err := client.Reservations().Get(t.Context(), "id")
			// Then
			require.NoError(t, err)
			require.Equal(t, MacReservationEndReason(value), got.EndReason)
			require.Equal(t, value, got.RawEndReason)
			require.Equal(t, MacReservationOriginExplicit, got.Origin)
		})
	}
}

func reservationWithSoftware(t *testing.T, software any) (*MacReservation, error) {
	t.Helper()
	fixture := reservationFixture()
	fixture["software"] = software
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
	return newTestClient(t, fake.Server).Reservations().Get(t.Context(), "id")
}

func TestReservationsReadMacSoftware(t *testing.T) {
	features := []MacReservationFeature{
		MacReservationFeatureNetworkPolicy, MacReservationFeatureOutboundProxy,
		MacReservationFeatureOutboundProxyCredentials, MacReservationFeatureOutboundProxyIdentity,
		MacReservationFeatureOutboundProxyTransparentTCP, MacReservationFeaturePassthroughDomains,
		MacReservationFeatureIdentityTokens, MacReservationFeatureIdentityFetch,
		MacReservationFeatureCACertificates, MacReservationFeatureDesktopResolution,
	}
	known := make([]string, len(features))
	for i, feature := range features {
		require.True(t, wire.MacReservationFeature(feature).Valid(), feature)
		known[i] = string(feature)
	}
	t.Run("every contract feature has a name", func(t *testing.T) {
		var contract struct {
			Components struct {
				Schemas struct {
					MacReservationFeature struct {
						Enum []string `json:"enum"`
					} `json:"MacReservationFeature"`
				} `json:"schemas"`
			} `json:"components"`
		}
		require.NoError(t, json.Unmarshal(readRouteSibling(t, "../contract/api-openapi.json"), &contract))
		require.ElementsMatch(t, contract.Components.Schemas.MacReservationFeature.Enum, known)
	})
	for name, test := range map[string]struct {
		software any
		want     MacReservationSoftware
	}{
		"every known feature": {
			map[string]any{"features": known},
			MacReservationSoftware{Features: features, RawFeatures: known},
		},
		"an unknown feature keeps its name and position": {
			map[string]any{"features": []string{"future_option", "outbound_proxy_transparent_tcp", "ca_certificates"}},
			MacReservationSoftware{
				Features: []MacReservationFeature{
					MacReservationFeatureUnknown, MacReservationFeatureOutboundProxyTransparentTCP, MacReservationFeatureCACertificates,
				},
				RawFeatures: []string{"future_option", "outbound_proxy_transparent_tcp", "ca_certificates"},
			},
		},
		"null details and no features": {
			map[string]any{"version": nil, "build_sha": nil, "built_at": nil, "features": []string{}},
			MacReservationSoftware{Features: []MacReservationFeature{}, RawFeatures: []string{}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := reservationWithSoftware(t, test.software)
			require.NoError(t, err)
			require.Equal(t, &test.want, got.Software)
		})
	}
}

func TestReservationsRejectMalformedMacSoftware(t *testing.T) {
	for _, test := range []struct {
		software any
		field    string
	}{
		{map[string]any{}, "software.features"},
		{map[string]any{"features": nil}, "software.features"},
		{map[string]any{"features": "network_policy"}, "software.features"},
		{map[string]any{"features": []any{1}}, "software.features[0]"},
		{map[string]any{"features": []any{nil}}, "software.features[0]"},
		{map[string]any{"features": []any{}, "version": 2}, "software.version"},
		{map[string]any{"features": []any{}, "build_sha": 2}, "software.build_sha"},
		{map[string]any{"features": []any{}, "built_at": "2026-10-19"}, "software.built_at"},
	} {
		_, err := reservationWithSoftware(t, test.software)
		require.ErrorIs(t, err, ErrBadRequest, test.field)
		require.ErrorContains(t, err, test.field)
	}
}

func TestReservationsRejectBadTimestamps(t *testing.T) {
	for _, name := range []string{
		"created_at", "activated_at", "pending_mac_started_at", "period_started_at", "period_end", "reissued_at", "ended_at",
	} {
		for _, value := range []string{"nope", "2026-10-20", "2026-10-20T00:00:00", "2026-10-20T00:00:00+24:00"} {
			t.Run(name+"/"+value, func(t *testing.T) {
				// Given
				fixture := reservationFixture()
				fixture[name] = value
				fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
				client := newTestClient(t, fake.Server)
				// When
				_, err := client.Reservations().Get(t.Context(), "id")
				// Then
				require.ErrorIs(t, err, ErrBadRequest)
				require.ErrorContains(t, err, name)
			})
		}
	}
}

func TestReservationsRejectBadNestedNumbers(t *testing.T) {
	for _, parent := range []string{"capacity", "resources_used"} {
		for _, name := range []string{"cores", "memory_mib", "disk_mib"} {
			for _, value := range []any{nil, "1", 1.5, 1e20} {
				t.Run(parent+"/"+name, func(t *testing.T) {
					// Given
					fixture := reservationFixture()
					fixture[parent] = map[string]any{"cores": 1, "memory_mib": 2, "disk_mib": 3, name: value}
					fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
					client := newTestClient(t, fake.Server)
					// When
					_, err := client.Reservations().Get(t.Context(), "id")
					// Then
					require.ErrorIs(t, err, ErrBadRequest)
					var sdkError *Error
					require.ErrorAs(t, err, &sdkError)
					require.Same(t, sdkError, err)
					require.ErrorContains(t, err, parent+"."+name)
				})
			}
		}
	}
}

func TestReservationsRejectDurationOverflow(t *testing.T) {
	// Given
	fixture := reservationFixture()
	fixture["period_seconds"] = int64(9223372037)
	fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
	client := newTestClient(t, fake.Server)
	// When
	_, err := client.Reservations().Get(t.Context(), "id")
	// Then
	require.ErrorIs(t, err, ErrBadRequest)
	require.ErrorContains(t, err, "period_seconds")
}

func TestReservations_whenTermDaysIsNotA32BitInteger_returnsBadRequest(t *testing.T) {
	for _, days := range []int64{1 << 31, -(1 << 31) - 1} {
		// Given
		fixture := reservationFixture()
		fixture["term_days"] = days
		fake := newFakeServer(t, map[string]http.HandlerFunc{"GET /reservations/id": jsonHandler(t, fixture)})
		// When
		_, err := newTestClient(t, fake.Server).Reservations().Get(t.Context(), "id")
		// Then
		require.ErrorIs(t, err, ErrBadRequest)
		require.ErrorContains(t, err, "response field term_days must be a 32-bit integer")
	}
}
