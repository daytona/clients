// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package sandboxtoken

import (
	"strings"

	"github.com/google/uuid"
)

const (
	base58Alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	maxBase58Len   = 22
	maxRegionLen   = 128
)

// SandboxUUID maps a sandbox ID as it appears in a toolbox URL (a UUID, or
// `sbx_<base58 of its 16 bytes>`, optionally followed by `-<region>`) to the
// canonical UUID a sandbox token's `sub` names, as the toolbox proxy does.
func SandboxUUID(id string) (string, bool) {
	if len(id) > len("sbx_")+maxBase58Len+1+maxRegionLen {
		return "", false
	}
	if parsed, err := uuid.Parse(id); err == nil && len(id) == 36 {
		return parsed.String(), true
	}
	body := strings.TrimPrefix(id, "sbx_")
	if pos := strings.IndexByte(body, '-'); pos > 0 && pos < len(body)-1 {
		if len(body)-pos-1 > maxRegionLen {
			return "", false
		}
		body = body[:pos]
	}
	return base58UUID(body)
}

func base58UUID(input string) (string, bool) {
	if input == "" || len(input) > maxBase58Len {
		return "", false
	}
	zeros := 0
	for zeros < len(input) && input[zeros] == base58Alphabet[0] {
		zeros++
	}
	little := make([]byte, 0, 16)
	for i := 0; i < len(input); i++ {
		carry := strings.IndexByte(base58Alphabet, input[i])
		if carry < 0 {
			return "", false
		}
		for k := range little {
			carry += int(little[k]) * 58
			little[k] = byte(carry & 0xff)
			carry >>= 8
		}
		for carry > 0 {
			little = append(little, byte(carry&0xff))
			carry >>= 8
		}
		if zeros+len(little) > 16 {
			return "", false
		}
	}
	out := make([]byte, zeros, 16)
	for i := len(little) - 1; i >= 0; i-- {
		out = append(out, little[i])
	}
	if len(out) != 16 {
		return "", false
	}
	value, err := uuid.FromBytes(out)
	if err != nil {
		return "", false
	}
	return value.String(), true
}
