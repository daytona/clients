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
	// OutboundProxy sends web traffic, or all outbound TCP with TransparentTCP,
	// through an HTTP or HTTPS forward proxy. Nil leaves egress unproxied.
	OutboundProxy *OutboundProxySpec
	// PassthroughDomains lists entries of AllowDomains whose TCP 443
	// connections are relayed by SNI without TLS termination: HTTP is not
	// inspected there, and secrets are never substituted on them. Nil or empty
	// omits the field, so every allowed domain is terminated. The API checks
	// that each entry is in AllowDomains and overlaps no attached secret's
	// allowed domains.
	PassthroughDomains []string
}

// OutboundProxySpec configures a forward proxy for outbound traffic.
type OutboundProxySpec struct {
	// URL is http:// or https://, a host and an optional port.
	URL string
	// CredentialsSecret names a project secret whose value is
	// username:password, sent to the proxy as basic proxy authorization. It
	// needs an https URL, and the secret's allowed domains must include the
	// proxy host (["*"] for an IP address host). Empty uses the proxy without
	// credentials and sends no credentials_secret.
	CredentialsSecret string
	// TransparentTCP sends all outbound TCP through the proxy instead of just
	// web traffic. It requires a supported reserved Mac without volumes and
	// blocks other traffic, including UDP. Omit the allow and passthrough lists.
	// BlockAll defaults to true in this mode and cannot be false. Enabling it
	// on a running sandbox closes open connections.
	TransparentTCP bool
}

// OutboundProxy is the forward proxy a policy sends egress through, as the API
// reports it.
type OutboundProxy struct {
	// URL is normalized: <scheme>://<host>:<port>.
	URL string
	// CredentialsSecret is empty when the proxy is used without credentials.
	CredentialsSecret string
	// TransparentTCP reports whether the proxy handles all outbound TCP.
	TransparentTCP bool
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
	// OutboundProxy is nil when egress is not proxied.
	OutboundProxy *OutboundProxy
	// PassthroughDomains are the allowed domains relayed without TLS
	// termination; empty when every allowed domain is terminated.
	PassthroughDomains []string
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
type IfMatchOptions struct {
	// IfMatch is printable ASCII without leading or trailing whitespace.
	IfMatch string
}

type networkPolicyWire struct {
	BlockAll      *bool              `json:"block_all,omitempty"`
	AllowCIDRs    *[]string          `json:"allow_cidrs,omitempty"`
	AllowDomains  *[]string          `json:"allow_domains,omitempty"`
	OutboundProxy *outboundProxyWire `json:"outbound_proxy,omitempty"`
	Passthrough   []string           `json:"passthrough_domains,omitempty"`
}

type outboundProxyWire struct {
	URL               string `json:"url"`
	CredentialsSecret string `json:"credentials_secret,omitempty"`
	TransparentTCP    bool   `json:"transparent_tcp,omitempty"`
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
	if len(spec.PassthroughDomains) > 0 {
		body.Passthrough = slices.Clone(spec.PassthroughDomains)
	}
	if proxy := spec.OutboundProxy; proxy != nil {
		// The API sends credentials to the proxy only over TLS.
		if proxy.CredentialsSecret != "" && !hasHTTPSScheme(proxy.URL) {
			return networkPolicyWire{}, badRequest(
				"network policy OutboundProxy.URL must use https when CredentialsSecret is set")
		}
		body.OutboundProxy = &outboundProxyWire{
			URL: proxy.URL, CredentialsSecret: proxy.CredentialsSecret, TransparentTCP: proxy.TransparentTCP,
		}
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
