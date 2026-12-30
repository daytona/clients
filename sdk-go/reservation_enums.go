// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

// MacReservationStatus is an observed reservation state.
type MacReservationStatus string

const (
	// MacReservationStatusUnknown indicates an unrecognized RawStatus.
	MacReservationStatusUnknown MacReservationStatus = "unknown"
	// MacReservationStatusPendingCharge means payment is pending.
	MacReservationStatusPendingCharge MacReservationStatus = "pending_charge"
	// MacReservationStatusPendingMac means a Mac is being assigned.
	MacReservationStatusPendingMac MacReservationStatus = "pending_mac"
	// MacReservationStatusActive means the reservation is active.
	MacReservationStatusActive MacReservationStatus = "active"
	// MacReservationStatusEnding means the reservation is ending.
	MacReservationStatusEnding MacReservationStatus = "ending"
	// MacReservationStatusReleased means the Mac has been released.
	MacReservationStatusReleased MacReservationStatus = "released"
	// MacReservationStatusFailed means the reservation failed.
	MacReservationStatusFailed MacReservationStatus = "failed"
)

// MacReservationOrigin describes how a reservation was purchased.
type MacReservationOrigin string

const (
	// MacReservationOriginUnknown indicates an unrecognized RawOrigin.
	MacReservationOriginUnknown MacReservationOrigin = "unknown"
	// MacReservationOriginExplicit means the reservation was explicitly purchased.
	MacReservationOriginExplicit MacReservationOrigin = "explicit"
	// MacReservationOriginAuto means auto-reserve purchased the reservation.
	MacReservationOriginAuto MacReservationOrigin = "auto"
)

// MacReservationEndReason describes why a reservation ended; empty means absent.
type MacReservationEndReason string

const (
	// MacReservationEndReasonUnknown indicates an unrecognized RawEndReason.
	MacReservationEndReasonUnknown MacReservationEndReason = "unknown"
	// MacReservationEndReasonExpired means the period expired.
	MacReservationEndReasonExpired MacReservationEndReason = "expired"
	// MacReservationEndReasonReleased means the reservation was released.
	MacReservationEndReasonReleased MacReservationEndReason = "released"
	// MacReservationEndReasonChargeFailed means payment failed.
	MacReservationEndReasonChargeFailed MacReservationEndReason = "charge_failed"
	// MacReservationEndReasonNotAccepted means the reservation was not accepted.
	MacReservationEndReasonNotAccepted MacReservationEndReason = "not_accepted"
	// MacReservationEndReasonReissued means the reservation was reissued.
	MacReservationEndReasonReissued MacReservationEndReason = "reissued"
	// MacReservationEndReasonOperator means an operator ended the reservation.
	MacReservationEndReasonOperator MacReservationEndReason = "operator"
)

// MacReservationFeature is a create option that needs support from the reservation's Mac.
type MacReservationFeature string

const (
	// MacReservationFeatureUnknown indicates an unrecognized entry of RawFeatures.
	MacReservationFeatureUnknown MacReservationFeature = "unknown"
	// MacReservationFeatureNetworkPolicy limits a sandbox's outbound network access with a network policy.
	MacReservationFeatureNetworkPolicy MacReservationFeature = "network_policy"
	// MacReservationFeatureOutboundProxy sends a sandbox's outbound traffic through your proxy.
	MacReservationFeatureOutboundProxy MacReservationFeature = "outbound_proxy"
	// MacReservationFeatureOutboundProxyCredentials signs in to that proxy with the credentials in a secret.
	MacReservationFeatureOutboundProxyCredentials MacReservationFeature = "outbound_proxy_credentials"
	// MacReservationFeatureOutboundProxyIdentity sends the sandbox's identity token to that proxy.
	MacReservationFeatureOutboundProxyIdentity MacReservationFeature = "outbound_proxy_identity"
	// MacReservationFeatureOutboundProxyTransparentTCP allows routing all outbound TCP through the proxy.
	MacReservationFeatureOutboundProxyTransparentTCP MacReservationFeature = "outbound_proxy_transparent_tcp"
	// MacReservationFeaturePassthroughDomains relays TLS connections to passthrough domains without decrypting them.
	MacReservationFeaturePassthroughDomains MacReservationFeature = "passthrough_domains"
	// MacReservationFeatureIdentityTokens adds identity tokens to a sandbox's requests.
	MacReservationFeatureIdentityTokens MacReservationFeature = "identity_tokens"
	// MacReservationFeatureIdentityFetch lets a sandbox fetch its own identity tokens.
	MacReservationFeatureIdentityFetch MacReservationFeature = "identity_fetch"
	// MacReservationFeatureCACertificates trusts your own certificate authorities in a sandbox.
	MacReservationFeatureCACertificates MacReservationFeature = "ca_certificates"
	// MacReservationFeatureDesktopResolution lets a create select the macOS desktop size.
	MacReservationFeatureDesktopResolution MacReservationFeature = "desktop_resolution"
)

func reservationStatus(raw string) MacReservationStatus {
	switch MacReservationStatus(raw) {
	case MacReservationStatusUnknown, MacReservationStatusPendingCharge, MacReservationStatusPendingMac,
		MacReservationStatusActive,
		MacReservationStatusEnding, MacReservationStatusReleased, MacReservationStatusFailed:
		return MacReservationStatus(raw)
	default:
		return MacReservationStatusUnknown
	}
}

func reservationOrigin(raw string) MacReservationOrigin {
	switch MacReservationOrigin(raw) {
	case MacReservationOriginUnknown, MacReservationOriginExplicit, MacReservationOriginAuto:
		return MacReservationOrigin(raw)
	default:
		return MacReservationOriginUnknown
	}
}

func reservationEndReason(raw string) MacReservationEndReason {
	switch MacReservationEndReason(raw) {
	case MacReservationEndReasonUnknown, MacReservationEndReasonExpired, MacReservationEndReasonReleased,
		MacReservationEndReasonChargeFailed,
		MacReservationEndReasonNotAccepted, MacReservationEndReasonReissued, MacReservationEndReasonOperator:
		return MacReservationEndReason(raw)
	default:
		return MacReservationEndReasonUnknown
	}
}

func reservationFeature(raw string) MacReservationFeature {
	switch MacReservationFeature(raw) {
	case MacReservationFeatureUnknown, MacReservationFeatureNetworkPolicy, MacReservationFeatureOutboundProxy,
		MacReservationFeatureOutboundProxyCredentials, MacReservationFeatureOutboundProxyIdentity,
		MacReservationFeatureOutboundProxyTransparentTCP, MacReservationFeaturePassthroughDomains,
		MacReservationFeatureIdentityTokens, MacReservationFeatureIdentityFetch,
		MacReservationFeatureCACertificates, MacReservationFeatureDesktopResolution:
		return MacReservationFeature(raw)
	default:
		return MacReservationFeatureUnknown
	}
}
