// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import "math"

func parseNetworkPolicyInfo(raw JSONValue, etag string) (*NetworkPolicyInfo, error) {
	object, err := parseObject(raw, "network policy")
	if err != nil {
		return nil, err
	}
	if etag == "" {
		return nil, badRequest("network policy response is missing the ETag header")
	}
	result := &NetworkPolicyInfo{ETag: etag}
	for _, entry := range []struct {
		name   string
		target *string
	}{
		{"applied_start_id", &result.AppliedStartID}, {"status", &result.Status}, {"error", &result.Error},
	} {
		*entry.target, err = field[string](object, entry.name, false)
		if err != nil {
			return nil, err
		}
	}
	result.DesiredRevision, err = integerField(object, "desired_revision", true)
	if err != nil {
		return nil, err
	}
	result.AppliedRevision, err = sandboxOptionalInteger(object, "applied_revision")
	if err != nil {
		return nil, err
	}
	for _, entry := range []struct {
		name   string
		target **NetworkPolicy
	}{{"desired", &result.Desired}, {"applied", &result.Applied}} {
		if !present(object[entry.name]) {
			continue
		}
		policy, parseErr := parseNetworkPolicy(object[entry.name], entry.name)
		if parseErr != nil {
			return nil, parseErr
		}
		*entry.target = policy
	}
	return result, nil
}

func parseNetworkPolicy(raw JSONValue, name string) (*NetworkPolicy, error) {
	object, err := parseObject(raw, name)
	if err != nil {
		return nil, err
	}
	// Qualify keys once at the boundary so every nested parser names its policy.
	object = jsonObject{
		name + ".version": object["version"], name + ".block_all": object["block_all"],
		name + ".allow_cidrs": object["allow_cidrs"], name + ".allow_domains": object["allow_domains"],
		name + ".outbound_proxy":      object["outbound_proxy"],
		name + ".passthrough_domains": object["passthrough_domains"],
	}
	policy := &NetworkPolicy{}
	policy.Version, err = integerField(object, name+".version", true)
	if err != nil {
		return nil, err
	}
	if policy.Version < math.MinInt32 || policy.Version > math.MaxInt32 {
		return nil, badRequest("response field " + name + ".version must be an int32")
	}
	policy.BlockAll, err = field[bool](object, name+".block_all", true)
	if err != nil {
		return nil, err
	}
	policy.AllowCIDRs, err = sandboxStringList(object, name+".allow_cidrs", true)
	if err != nil {
		return nil, err
	}
	policy.AllowDomains, err = sandboxStringList(object, name+".allow_domains", false)
	if err != nil {
		return nil, err
	}
	policy.PassthroughDomains, err = sandboxStringList(object, name+".passthrough_domains", false)
	if err != nil {
		return nil, err
	}
	if proxy := object[name+".outbound_proxy"]; present(proxy) {
		policy.OutboundProxy, err = parseOutboundProxy(proxy, name+".outbound_proxy")
		if err != nil {
			return nil, err
		}
	}
	return policy, nil
}

func parseOutboundProxy(raw JSONValue, name string) (*OutboundProxy, error) {
	object, err := parseObject(raw, name)
	if err != nil {
		return nil, err
	}
	object = jsonObject{
		name + ".url":                object["url"],
		name + ".credentials_secret": object["credentials_secret"],
		name + ".transparent_tcp":    object["transparent_tcp"],
	}
	proxy := &OutboundProxy{}
	proxy.URL, err = field[string](object, name+".url", true)
	if err != nil {
		return nil, err
	}
	proxy.CredentialsSecret, err = field[string](object, name+".credentials_secret", false)
	if err != nil {
		return nil, err
	}
	proxy.TransparentTCP, err = field[bool](object, name+".transparent_tcp", false)
	if err != nil {
		return nil, err
	}
	return proxy, nil
}

// Parse elements individually: encoding/json otherwise accepts null as "".
func sandboxStringList(object jsonObject, name string, required bool) ([]string, error) {
	rows, err := field[[]JSONValue](object, name, required)
	if err != nil {
		return nil, err
	}
	if rows == nil {
		return nil, nil
	}
	values := make([]string, len(rows))
	for index, raw := range rows {
		value, parseErr := field[string](jsonObject{name: raw}, name, true)
		if parseErr != nil {
			return nil, parseErr
		}
		values[index] = value
	}
	return values, nil
}

func sandboxOptionalInteger(object jsonObject, name string) (*int64, error) {
	if !present(object[name]) {
		return nil, nil //nolint:nilnil // An absent optional integer is represented by nil.
	}
	value, err := integerField(object, name, true)
	if err != nil {
		return nil, err
	}
	return &value, nil
}
