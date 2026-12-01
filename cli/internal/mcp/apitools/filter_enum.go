// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"bytes"
	"encoding/json"
	"math/big"
	"strconv"
	"strings"
)

func matchesResponseEnum(n *responseNode, raw json.RawMessage) bool {
	if len(n.scalar) > 0 && bytes.Equal(n.scalar, bytes.TrimSpace(raw)) {
		return true
	}
	value, err := parseResponseJSON(raw)
	return err == nil && equalResponseNodes(n, value)
}

func equalResponseNodes(a, b *responseNode) bool {
	if a.kind != b.kind {
		return false
	}
	switch a.kind {
	case '"':
		return nodeString(a) == nodeString(b)
	case '0':
		// An attacker-controlled exponent must not make big.Rat allocate an
		// enormous integer. Unusual numbers conservatively match alternatives,
		// retaining all their redaction rules instead of selecting a weaker one.
		if !boundedEnumNumber(a.scalar) || !boundedEnumNumber(b.scalar) {
			return true
		}
		left, leftOK := new(big.Rat).SetString(string(a.scalar))
		right, rightOK := new(big.Rat).SetString(string(b.scalar))
		return leftOK && rightOK && left.Cmp(right) == 0
	case '{':
		if len(a.object) != len(b.object) {
			return false
		}
		for name, child := range a.object {
			other := b.object[name]
			if other == nil || !equalResponseNodes(child, other) {
				return false
			}
		}
		return true
	case '[':
		if len(a.array) != len(b.array) {
			return false
		}
		for i, child := range a.array {
			if !equalResponseNodes(child, b.array[i]) {
				return false
			}
		}
		return true
	default:
		return bytes.Equal(a.scalar, b.scalar)
	}
}

func boundedEnumNumber(raw json.RawMessage) bool {
	if len(raw) > 1024 {
		return false
	}
	if i := strings.IndexAny(string(raw), "eE"); i >= 0 {
		exponent, err := strconv.Atoi(string(raw[i+1:]))
		return err == nil && exponent >= -1024 && exponent <= 1024
	}
	return true
}
