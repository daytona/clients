// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"slices"
	"strings"
)

// NetworkPolicySpec is a network-policy request, without a read-side version.
// A domain allow-list implies blocking all other egress unless BlockAll is set.
type NetworkPolicySpec struct {
	// BlockAll blocks all egress except the allow-lists; nil uses server defaults.
	BlockAll *bool
	// AllowCIDRs allows these CIDRs. Nil omits the field; an empty slice sends [].
	// Nonempty CIDRs require BlockAll=true or a non-null domain allow-list.
	AllowCIDRs []string
	// AllowDomains allows these domains. A nil pointer omits the field; a pointer
	// to a nil slice sends null; a pointer to an empty slice sends [].
	// A non-null domain list cannot be combined with BlockAll=false.
	AllowDomains *[]string
	// PassthroughDomains lists domains whose TCP 443 connections are forwarded
	// by SNI without TLS termination, so the client sees the upstream's own
	// certificate (for certificate pinning, mTLS and HTTP/2). Each entry must
	// also be an entry of AllowDomains. Secrets are never substituted on these
	// connections: the API refuses an entry that a bound secret's allowed
	// domains cover. Nil omits the field; an empty slice sends [], which the
	// API treats as omission.
	PassthroughDomains []string
	// OutboundProxy sends web egress through an HTTP or HTTPS forward proxy;
	// nil leaves egress unproxied.
	OutboundProxy *OutboundProxySpec
}

// OutboundProxySpec is the forward proxy a network-policy request sends web
// egress through.
type OutboundProxySpec struct {
	// URL is http:// or https://, a host and an optional port.
	URL string
	// CredentialsSecret names a project secret whose value is
	// username:password, sent to the proxy as basic proxy authorization. It
	// needs an https URL, and the secret's allowed domains must include the
	// proxy host (["*"] for an IP address host). Empty uses the proxy without
	// credentials and sends no credentials_secret.
	CredentialsSecret string
}

// OutboundProxy is the forward proxy a policy sends egress through, as the API
// reports it.
type OutboundProxy struct {
	// URL is normalized: <scheme>://<host>:<port>.
	URL string
	// CredentialsSecret is empty when the proxy is used without credentials.
	CredentialsSecret string
}

// NetworkPolicy is a versioned policy reported by the API.
type NetworkPolicy struct {
	// Version is the policy schema version.
	Version int64
	// BlockAll reports whether unspecified egress is blocked.
	BlockAll bool
	// AllowCIDRs is the permitted CIDR list.
	AllowCIDRs []string
	// AllowDomains is nil when the domain allow-list is absent.
	AllowDomains []string
	// PassthroughDomains lists the domains forwarded without TLS termination;
	// nil when there are none.
	PassthroughDomains []string
	// OutboundProxy is nil when egress is not proxied.
	OutboundProxy *OutboundProxy
}

// NetworkPolicyInfo contains desired and applied policy state. Updates apply
// asynchronously. ETag is required for the next conditional update or reset.
type NetworkPolicyInfo struct {
	// Desired is nil when the sandbox uses the default policy.
	Desired *NetworkPolicy
	// DesiredRevision is the requested revision.
	DesiredRevision int64
	// ETag is the opaque concurrency token, including its quotes.
	ETag string
	// Applied is nil when no sandbox-specific policy is applied.
	Applied *NetworkPolicy
	// AppliedRevision is nil until an applied revision is reported.
	AppliedRevision *int64
	// AppliedStartID identifies the boot that applied the policy.
	AppliedStartID string
	// Status is the open server apply-state vocabulary, such as pending or applied.
	Status string
	// Error is the server's apply failure explanation.
	Error string
}

// IfMatchOptions requires an exact ETag from the last read. Nil options or an
// empty IfMatch return ErrBadRequest; no unconditional update is performed.
// CancelProcessExitAction is the exception: with nil options or an empty
// IfMatch it reads the armed action's ID and cancels it; a non-empty IfMatch is
// sent as given.
type IfMatchOptions struct {
	// IfMatch is printable ASCII without leading or trailing whitespace.
	IfMatch string
}

type networkPolicyWire struct {
	BlockAll           *bool              `json:"block_all,omitempty"`
	AllowCIDRs         *[]string          `json:"allow_cidrs,omitempty"`
	AllowDomains       *[]string          `json:"allow_domains,omitempty"`
	PassthroughDomains *[]string          `json:"passthrough_domains,omitempty"`
	OutboundProxy      *outboundProxyWire `json:"outbound_proxy,omitempty"`
}

type outboundProxyWire struct {
	URL               string `json:"url"`
	CredentialsSecret string `json:"credentials_secret,omitempty"`
}

func networkPolicyBody(spec NetworkPolicySpec) (networkPolicyWire, error) {
	domains := spec.AllowDomains != nil && *spec.AllowDomains != nil
	if domains && spec.BlockAll != nil && !*spec.BlockAll {
		return networkPolicyWire{}, newSDKError(CodeNetworkPolicyDomainsRequireBlockAll, 400,
			"network policy AllowDomains requires BlockAll to be true or omitted")
	}
	if len(spec.AllowCIDRs) > 0 && (spec.BlockAll == nil || !*spec.BlockAll) && !domains {
		return networkPolicyWire{}, badRequest(
			"network policy AllowCIDRs restricts egress only with BlockAll=true or AllowDomains")
	}
	body := networkPolicyWire{BlockAll: clonePointer(spec.BlockAll)}
	if spec.AllowCIDRs != nil {
		cidrs := slices.Clone(spec.AllowCIDRs)
		body.AllowCIDRs = &cidrs
	}
	if spec.AllowDomains != nil {
		domains := slices.Clone(*spec.AllowDomains)
		body.AllowDomains = &domains
	}
	if spec.PassthroughDomains != nil {
		passthrough := slices.Clone(spec.PassthroughDomains)
		body.PassthroughDomains = &passthrough
	}
	if proxy := spec.OutboundProxy; proxy != nil {
		// The API sends credentials to the proxy only over TLS.
		if proxy.CredentialsSecret != "" && !hasHTTPSScheme(proxy.URL) {
			return networkPolicyWire{}, badRequest(
				"network policy OutboundProxy.URL must use https when CredentialsSecret is set")
		}
		body.OutboundProxy = &outboundProxyWire{URL: proxy.URL, CredentialsSecret: proxy.CredentialsSecret}
	}
	return body, nil
}

func hasHTTPSScheme(url string) bool {
	const scheme = "https://"
	return len(url) >= len(scheme) && strings.EqualFold(url[:len(scheme)], scheme)
}

func sandboxIfMatch(opts *IfMatchOptions) error {
	if opts == nil {
		return badRequest("IfMatch must contain the ETag of the last read")
	}
	return headerText(opts.IfMatch, "IfMatch")
}
