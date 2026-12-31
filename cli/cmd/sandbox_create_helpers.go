// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package cmd

import (
	"encoding/json"
	"math"
	"os"
	"strings"

	"github.com/daytona/clients/cli/internal/app"
	"github.com/daytona/clients/cli/internal/cerr"
	"github.com/daytona/clients/cli/internal/input"
	"github.com/daytona/clients/cli/internal/workload"
	"github.com/spf13/cobra"
)

// sf.imageOptional: the surface boots the platform default image when the
// body names none (Linux `sandbox create`); a present but blank image stays a
// usage error. sf.gpu: the image is the positional argument, which wins over
// the body's.
func buildSandboxCreateBody(cmd *cobra.Command, a *app.App, flags sandboxCreateFlags, sf createSurface) (input.Body, error) {
	body, err := input.Load(a.Globals.File, os.Stdin, false)
	if err != nil {
		return nil, err
	}
	if body["wait_seconds"] != nil && a.Globals.NoWait {
		return nil, cerr.Usage("wait_seconds in --file does not combine with --no-wait").WithHint("drop wait_seconds or --no-wait")
	}
	if cmd.Flags().Changed("idempotency-key") {
		delete(body, "idempotency_key")
	}
	if _, ok := body["volumes"]; ok && cmd.Flags().Lookup("volume") == nil {
		return nil, cerr.Usage("volumes is not supported on this create command; remove it from --file")
	}
	if a.Globals.Region != "" {
		body.Set("region_id", a.Globals.Region)
	}
	workload.SetIfChanged(body, cmd.Flags(), "name", "name", flags.name)
	workload.SetIfChanged(body, cmd.Flags(), "cpu", "cpu", flags.cpu)
	workload.SetIfChanged(body, cmd.Flags(), "cores", "cores", flags.cores)
	workload.SetIfChanged(body, cmd.Flags(), "memory", "memory_mib", flags.memory)
	workload.SetIfChanged(body, cmd.Flags(), "disk", "disk_mib", flags.disk)
	workload.SetIfChanged(body, cmd.Flags(), "cpu-max", "cores_max", flags.cpuMax)
	workload.SetIfChanged(body, cmd.Flags(), "memory-max", "memory_max_mib", flags.memoryMax)
	workload.SetIfChanged(body, cmd.Flags(), "disk-max", "disk_max_mib", flags.diskMax)
	workload.SetIfChanged(body, cmd.Flags(), "cpu-arch", "cpu_arch", flags.cpuArch)
	workload.SetIfChanged(body, cmd.Flags(), "cpu-type", "cpu_type", flags.cpuType)
	workload.SetIfChanged(body, cmd.Flags(), "user", "user", flags.user)
	workload.SetIfChanged(body, cmd.Flags(), "persistent", "persistent", flags.persistent)
	workload.SetIfChanged(body, cmd.Flags(), "spot", "spot", flags.spot)
	workload.SetIfChanged(body, cmd.Flags(), "kvm", "kvm", flags.kvm)
	workload.SetIfChanged(body, cmd.Flags(), "server-wait", "wait_seconds", flags.wait.seconds)
	if err := setCreateTimeout(body, cmd.Flags(), flags.createTTL); err != nil {
		return nil, err
	}
	workload.SetIfChanged(body, cmd.Flags(), "reservation", "reservation", flags.reservation)
	workload.SetIfChanged(body, cmd.Flags(), "auto-renew", "auto_renew", flags.autoRenew)
	workload.SetIfChanged(body, cmd.Flags(), "model", "model", flags.macModel)
	if cmd.Flags().Changed("desktop-resolution") {
		size, ok := macosDesktopSizes[flags.macResolution]
		if !ok {
			return nil, invalidMacosResolution()
		}
		workload.NestedBody(body, "desktop").Set("resolution", input.Body{"width": size.width, "height": size.height})
	}
	if cmd.Flags().Changed(caCertificateFlag) {
		certificates, err := readCACertificates(flags.caCertFiles)
		if err != nil {
			return nil, err
		}
		body.Set("ca_certificates", certificates)
	}
	if err := workload.SetKVMapIfChanged(body, cmd.Flags(), "env", "env", "--env", flags.env); err != nil {
		return nil, err
	}
	if err := workload.SetKVMapIfChanged(body, cmd.Flags(), "label", "labels", "--label", flags.labels); err != nil {
		return nil, err
	}
	if err := stampNameLabel(body); err != nil {
		return nil, err
	}
	if cmd.Flags().Changed("secret") {
		for _, name := range flags.secrets {
			if strings.TrimSpace(name) == "" {
				return nil, cerr.Usage("--secret must not be blank").WithHint("pass a project secret name")
			}
		}
	}
	workload.SetSliceIfChanged(body, cmd.Flags(), "secret", "secrets", flags.secrets)
	if cmd.Flags().Changed("port") {
		ports, err := workload.ParsePorts(flags.ports)
		if err != nil {
			return nil, err
		}
		body.Set("ports", ports)
	}
	if cmd.Flags().Changed("volume") {
		volumes, err := workload.ParseVolumeMounts(flags.volumes)
		if err != nil {
			return nil, err
		}
		body.Set("volumes", volumes)
	}
	if err := checkCPUMax(body); err != nil {
		return nil, err
	}
	if err := setNetworkPolicy(cmd, body, flags); err != nil {
		return nil, err
	}
	policy, ok := body["network_policy"].(input.Body)
	if !ok {
		policy, _ = body["network_policy"].(map[string]any)
	}
	proxy, _ := policy["outbound_proxy"].(map[string]any)
	if value, present := proxy["transparent_tcp"]; present && value == nil {
		return nil, cerr.Usage("network_policy.outbound_proxy.transparent_tcp must be a boolean")
	}
	if proxy["transparent_tcp"] == true {
		if !sf.macos {
			return nil, cerr.Usage("network_policy.outbound_proxy.transparent_tcp requires a macOS sandbox")
		}
		// checkMacosCreate checks the decoded lists, including empty lists.
	} else {
		// Without default deny, a CIDR list would leave the sandbox open.
		if cmd.Flags().Changed("allow-cidr") && policy["block_all"] != true && policy["allow_domains"] == nil {
			return nil, cerr.Usage("--allow-cidr restricts egress only with --block-all or --allow-domain; without them the policy is open")
		}
		if err := checkPassthroughDomains(policy["passthrough_domains"], policy["allow_domains"]); err != nil {
			return nil, err
		}
	}
	if cmd.Flags().Changed("lifecycle-timeout") {
		workload.NestedBody(body, "lifecycle_policy").Set("timeout_seconds", flags.lifecycleTTL.seconds)
	}
	if cmd.Flags().Changed("on-lifecycle-timeout") {
		workload.NestedBody(body, "lifecycle_policy").Set("on_timeout", flags.onLifecycleTTL)
	}
	if cmd.Flags().Changed("idle-timeout") {
		workload.NestedBody(body, "lifecycle_policy").Set("idle_expiry_seconds", flags.idleTimeout.seconds)
	}
	if cmd.Flags().Changed("on-idle-timeout") {
		workload.NestedBody(body, "lifecycle_policy").Set("on_idle_timeout", flags.onIdleTimeout)
	}
	workload.SetNestedIfChanged(body, cmd.Flags(), "wake-on-request", "lifecycle_policy", "wake_on_request", flags.wakeOnRequest)
	if sf.gpu {
		if err := setGpuCreateFields(cmd, body, flags); err != nil {
			return nil, err
		}
		return body, nil
	}
	if sf.snapshot {
		if _, ok := body["image"]; ok {
			return nil, cerr.Usage("a from-snapshot create has no `image`; remove it from --file")
		}
		body.Set("snapshot", flags.snapshot)
		return body, nil
	}
	if cmd.Flags().Changed("image") {
		body.Set("image", flags.image)
	}
	if sf.imageOptional {
		if image, ok := body["image"]; ok && image == nil {
			delete(body, "image")
		}
		if _, ok := body["image"]; ok && !bootSourceSet(body["image"]) {
			if !cmd.Flags().Changed("image") {
				return nil, cerr.Usage("image must not be empty; omit it to boot the platform default image")
			}
			return nil, cerr.Usage("--image must not be empty; omit it to boot the platform default image")
		}
		return body, nil
	}
	if !bootSourceSet(body["image"]) {
		return nil, cerr.Usage("--image is required")
	}
	return body, nil
}

// nameLabel is the label a named create stamps with the name, as the SDKs
// do: their find_by_name matches on it.
const nameLabel = "name"

// stampNameLabel checks the create's name and stamps it as labels["name"].
// A blank name is refused (omit it for a generated name), and so is an
// explicit labels["name"] that disagrees with it.
func stampNameLabel(body input.Body) error {
	raw, ok := body["name"]
	if !ok || raw == nil {
		return nil
	}
	name, ok := raw.(string)
	if !ok {
		return nil // the typed decode reports a wrong type
	}
	if strings.TrimSpace(name) == "" {
		return cerr.Usage("--name (name) must not be blank; omit it for a generated name")
	}
	labels := map[string]any{}
	switch current := body["labels"].(type) {
	case nil:
	case map[string]any:
		labels = current
	case map[string]string: // from --label
		for k, v := range current {
			labels[k] = v
		}
	default:
		return nil // not an object: the typed decode reports it
	}
	if existing, present := labels[nameLabel]; present && existing != name {
		return cerr.Usage("label %q (%v) disagrees with --name (%s); the name label is stamped from the name, pass one or the other", nameLabel, existing, name)
	}
	labels[nameLabel] = name
	body.Set("labels", labels)
	return nil
}

func bootSourceSet(value any) bool {
	if value == nil {
		return false
	}
	if text, ok := value.(string); ok {
		return strings.TrimSpace(text) != ""
	}
	return true
}

const passthroughDomainFlag = "passthrough-domain"

const passthroughNeedsAllowDomain = "--passthrough-domain needs --allow-domain: each passthrough entry must also be an allowed domain"

func passthroughDomainUsage(prefix string) string {
	return prefix + "an --allow-domain entry whose HTTPS (TCP 443) connections are relayed without TLS termination: no HTTP inspection and no secret substitution on them (repeatable)"
}

// setNetworkPolicy maps the network-policy flags onto `network_policy`
// on Linux, macOS and Windows creates. A domain list implies default-deny: an
// omitted --block-all is left for the API to normalize to true, and an
// explicit --block-all=false beside --allow-domain is the same usage error the
// API answers with NETWORK_POLICY_DOMAINS_REQUIRE_BLOCK_ALL.
func setNetworkPolicy(cmd *cobra.Command, body input.Body, flags sandboxCreateFlags) error {
	changed := cmd.Flags().Changed
	proxyChanged := changed(outboundProxyFlag) || changed(outboundProxySecretFlag) || changed(transparentTCPFlag)
	if !changed("allow-domain") && !changed("allow-cidr") && !changed("block-all") && !proxyChanged && !changed(passthroughDomainFlag) {
		return nil
	}
	if changed("allow-domain") && changed("block-all") && !flags.blockAll {
		return cerr.Usage("--allow-domain implies --block-all; --block-all=false is rejected (NETWORK_POLICY_DOMAINS_REQUIRE_BLOCK_ALL)")
	}
	policy := workload.NestedBody(body, "network_policy")
	if proxyChanged {
		if err := setOutboundProxy(cmd, policy, flags.proxyURL, flags.proxySecret); err != nil {
			return err
		}
	}
	if changed("allow-domain") {
		policy.Set("allow_domains", flags.allowDomains)
	}
	if changed("allow-cidr") {
		policy.Set("allow_cidrs", flags.allowCIDRs)
	}
	if changed(passthroughDomainFlag) {
		policy.Set("passthrough_domains", flags.passthrough)
	}
	if changed("block-all") {
		policy.Set("block_all", flags.blockAll)
	}
	return nil
}

// checkPassthroughDomains refuses, before any request, a passthrough entry
// that is not in the policy's allow_domains (flags or --file, merged), as the
// API does: an entry must appear there, compared the way the API normalizes
// both lists (lowercased, one trailing dot removed). A `*.` entry matches
// only the same `*.` entry: it covers subdomains in both lists alike.
func checkPassthroughDomains(passthroughRaw, allowRaw any) error {
	passthrough, err := domainList(passthroughRaw, "passthrough_domains")
	if err != nil || len(passthrough) == 0 {
		return err
	}
	if allowRaw == nil {
		return cerr.Usage(passthroughNeedsAllowDomain)
	}
	allowList, err := domainList(allowRaw, "allow_domains")
	if err != nil {
		return err
	}
	allowed := map[string]bool{}
	for _, domain := range allowList {
		allowed[normalizeDomain(domain)] = true
	}
	for _, domain := range passthrough {
		if !allowed[normalizeDomain(domain)] {
			return cerr.Usage("--passthrough-domain %q is not an --allow-domain entry: each passthrough entry must also be an allowed domain", domain)
		}
	}
	return nil
}

// domainList reads a domain list from flags or a --file body. An item that is
// not a string (a null included) is refused rather than dropped, so it cannot
// slip past the membership check; a value that is not a list is left to the
// request decoding, which refuses it.
func domainList(raw any, field string) ([]string, error) {
	switch value := raw.(type) {
	case []string:
		return value, nil
	case []any:
		out := make([]string, 0, len(value))
		for i, item := range value {
			text, ok := item.(string)
			if !ok {
				return nil, cerr.Usage("network_policy.%s[%d] must be a string", field, i)
			}
			out = append(out, text)
		}
		return out, nil
	}
	return nil, nil
}

func normalizeDomain(domain string) string {
	return strings.ToLower(strings.TrimSuffix(domain, "."))
}

// checkCPUMax refuses a CPU limit that is not a positive multiple of 0.5
// cores (from --cpu-max or the file's cores_max) before any request.
func checkCPUMax(body input.Body) error {
	raw, ok := lookupField(body, "cores_max")
	if !ok || raw == nil {
		return nil
	}
	var v float64
	switch n := raw.(type) {
	case float64:
		v = n
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return cerr.Usage("cores_max must be a number")
		}
		v = f
	default:
		return nil // the typed decode reports a wrong type
	}
	if v <= 0 || math.Mod(v*2, 1) != 0 {
		return cerr.Usage("--cpu-max (cores_max) must be a positive multiple of 0.5 cores, got %v", v)
	}
	return nil
}
