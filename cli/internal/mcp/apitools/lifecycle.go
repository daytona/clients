// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"strconv"
)

func (e executor) defaults(ctx context.Context, call *apiRequest) error {
	if call.op.Policy != "create" {
		if call.op.Policy == "fork" {
			call.notes = append(call.notes, "the fork keeps its source's lifecycle policy; use update_sandbox_lifecycle_policy to change it")
		}
		return nil
	}
	body, err := objectBody(call.body)
	if err != nil {
		return err
	}
	policy, err := objectBody(body["lifecycle_policy"])
	if err != nil {
		return invalid("lifecycle_policy must be an object or null")
	}
	if _, exists := policy["timeout_seconds"]; !exists {
		lifetime := int64(14400)
		if maximum, err := e.deps.LifetimeMaximum(ctx); err == nil && maximum > 0 {
			lifetime = min(lifetime, maximum)
		}
		policy["timeout_seconds"] = json.RawMessage(strconv.FormatInt(lifetime, 10))
		call.defaultTTL = true
		call.notes = append(call.notes, "added lifecycle_policy.timeout_seconds="+strconv.FormatInt(lifetime, 10))
		if _, exists := policy["on_timeout"]; !exists {
			policy["on_timeout"] = json.RawMessage(`"delete"`)
			call.defaultAction = true
			call.notes = append(call.notes, "added lifecycle_policy.on_timeout=delete")
		}
	}
	if _, exists := policy["idle_expiry_seconds"]; !exists {
		policy["idle_expiry_seconds"] = json.RawMessage("1800")
		call.notes = append(call.notes, "added lifecycle_policy.idle_expiry_seconds=1800")
		if _, exists := policy["on_idle_timeout"]; !exists {
			policy["on_idle_timeout"] = json.RawMessage(`"delete"`)
			call.notes = append(call.notes, "added lifecycle_policy.on_idle_timeout=delete")
		}
	}
	labels, err := objectBody(body["labels"])
	if err != nil {
		return invalid("labels must be an object")
	}
	if _, exists := labels["created_by"]; !exists {
		labels["created_by"] = json.RawMessage(`"daytona-mcp"`)
		call.notes = append(call.notes, "added labels.created_by=daytona-mcp")
	}
	body["lifecycle_policy"], err = json.Marshal(policy)
	if err != nil {
		return err
	}
	body["labels"], err = json.Marshal(labels)
	if err != nil {
		return err
	}
	call.body, err = json.Marshal(body)
	return err
}

func objectBody(raw json.RawMessage) (map[string]json.RawMessage, error) {
	object := make(map[string]json.RawMessage)
	if len(raw) == 0 || string(raw) == "null" {
		return object, nil
	}
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, invalid("body must be a JSON object")
	}
	return object, nil
}

func (call *apiRequest) removeDefaultLifetime() error {
	body, err := objectBody(call.body)
	if err != nil {
		return err
	}
	policy, err := objectBody(body["lifecycle_policy"])
	if err != nil {
		return err
	}
	delete(policy, "timeout_seconds")
	if call.defaultAction {
		delete(policy, "on_timeout")
	}
	body["lifecycle_policy"], err = json.Marshal(policy)
	if err != nil {
		return err
	}
	if call.retryKey != "" {
		key := fallbackKey(call.retryKey)
		if call.bodyKey {
			if body["idempotency_key"], err = json.Marshal(key); err != nil {
				return err
			}
		}
		if !call.bodyKey || call.idempotencyKey != "" {
			call.idempotencyKey = key
		}
	}
	call.body, err = json.Marshal(body)
	call.defaultTTL = false
	call.notes = append(call.notes, "the API refused the default timeout_seconds; retried without the default lifetime so project defaults apply")
	return err
}
