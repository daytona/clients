// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	gen "github.com/daytona/clients/cli/gen/api"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
)

const (
	outboundProxyFlag       = "outbound-proxy"
	outboundProxySecretFlag = "outbound-proxy-credentials-secret"
	transparentTCPFlag      = "outbound-proxy-transparent-tcp"
)

func addOutboundProxyFlags(f *pflag.FlagSet, proxyURL, secret *string, prefix string) {
	f.StringVar(proxyURL, outboundProxyFlag, "", prefix+"send web egress through this http:// or https:// forward proxy")
	f.StringVar(secret, outboundProxySecretFlag, "", prefix+"project secret holding the proxy's username:password (needs an https --outbound-proxy)")
}

func addTransparentTCPFlag(f *pflag.FlagSet) *bool {
	return f.Bool(transparentTCPFlag, false, "send all TCP through --outbound-proxy and block other traffic, including UDP (macOS only; no volumes or allow lists; implies --block-all). Use an existing reservation: daytona reservation get ID -o table must list outbound_proxy_transparent_tcp under software_features")
}

func outboundProxySettings(cmd *cobra.Command, proxyURL, secret string) (*gen.OutboundProxySettings, error) {
	changed := cmd.Flags().Changed
	if !changed(outboundProxyFlag) {
		if changed(transparentTCPFlag) {
			return nil, cerr.Usage("--%s needs --%s", transparentTCPFlag, outboundProxyFlag)
		}
		if changed(outboundProxySecretFlag) {
			return nil, cerr.Usage("--%s needs --%s", outboundProxySecretFlag, outboundProxyFlag)
		}
		return nil, nil //nolint:nilnil // No flag: no proxy settings.
	}
	if strings.TrimSpace(proxyURL) == "" {
		return nil, cerr.Usage("--%s must not be blank", outboundProxyFlag).WithHint("pass the proxy URL, e.g. https://proxy.example.com:8443")
	}
	settings := &gen.OutboundProxySettings{Url: proxyURL}
	if changed(transparentTCPFlag) {
		if enabled, _ := cmd.Flags().GetBool(transparentTCPFlag); enabled {
			settings.TransparentTcp = &enabled
		}
	}
	if changed(outboundProxySecretFlag) {
		if strings.TrimSpace(secret) == "" {
			return nil, cerr.Usage("--%s must not be blank", outboundProxySecretFlag).WithHint("pass a project secret name")
		}
		if len(proxyURL) < len("https://") || !strings.EqualFold(proxyURL[:len("https://")], "https://") {
			return nil, cerr.Usage("--%s needs an https:// --%s", outboundProxySecretFlag, outboundProxyFlag)
		}
		settings.CredentialsSecret = &secret
	}
	return settings, nil
}

// setOutboundProxy replaces the policy's outbound_proxy (from --file) with the
// flags' proxy.
func setOutboundProxy(cmd *cobra.Command, policy input.Body, proxyURL, secret string) error {
	settings, err := outboundProxySettings(cmd, proxyURL, secret)
	if err != nil || settings == nil {
		return err
	}
	proxy := map[string]any{"url": settings.Url}
	if settings.CredentialsSecret != nil {
		proxy["credentials_secret"] = *settings.CredentialsSecret
	}
	if settings.TransparentTcp != nil {
		proxy["transparent_tcp"] = *settings.TransparentTcp
	}
	policy.Set("outbound_proxy", proxy)
	return nil
}

func usesTransparentTCP(policy *gen.SetSandboxNetworkPolicyRequest) bool {
	return policy != nil && policy.OutboundProxy != nil && policy.OutboundProxy.TransparentTcp != nil && *policy.OutboundProxy.TransparentTcp
}

func checkTransparentTCPRules(policy *gen.SetSandboxNetworkPolicyRequest) error {
	if policy.BlockAll != nil && !*policy.BlockAll {
		return cerr.Usage("--%s (transparent_tcp) implies --block-all; remove --block-all=false", transparentTCPFlag)
	}
	if policy.AllowDomains != nil || (policy.AllowCidrs != nil && len(*policy.AllowCidrs) > 0) ||
		(policy.PassthroughDomains != nil && len(*policy.PassthroughDomains) > 0) {
		return cerr.Usage("--%s (transparent_tcp) cannot be combined with --allow-domain, --allow-cidr or --passthrough-domain", transparentTCPFlag)
	}
	return nil
}
