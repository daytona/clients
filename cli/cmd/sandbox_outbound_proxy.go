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
)

func addOutboundProxyFlags(f *pflag.FlagSet, proxyURL, secret *string, prefix string) {
	f.StringVar(proxyURL, outboundProxyFlag, "", prefix+"send web egress through this http:// or https:// forward proxy (Linux only)")
	f.StringVar(secret, outboundProxySecretFlag, "", prefix+"project secret holding the proxy's username:password (needs an https --outbound-proxy)")
}

// outboundProxySettings checks the outbound-proxy flags: a credentials secret
// needs --outbound-proxy, and the API sends credentials to the proxy only over
// https. Everything else about the URL is left to the API.
func outboundProxySettings(cmd *cobra.Command, proxyURL, secret string) (*gen.OutboundProxySettings, error) {
	changed := cmd.Flags().Changed
	if !changed(outboundProxyFlag) {
		if changed(outboundProxySecretFlag) {
			return nil, cerr.Usage("--%s needs --%s", outboundProxySecretFlag, outboundProxyFlag)
		}
		return nil, nil //nolint:nilnil // No flag: no proxy settings.
	}
	if strings.TrimSpace(proxyURL) == "" {
		return nil, cerr.Usage("--%s must not be blank", outboundProxyFlag).WithHint("pass the proxy URL, e.g. https://proxy.example.com:8443")
	}
	settings := &gen.OutboundProxySettings{Url: proxyURL}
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
	policy.Set("outbound_proxy", proxy)
	return nil
}
