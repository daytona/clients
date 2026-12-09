// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"bytes"
	"encoding/json"
	"math/big"
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
)

type parameters struct {
	path  string
	query url.Values
}

func parseParameters(op apiindex.Operation, in ReadInput) (parameters, error) {
	result := parameters{path: op.Path, query: make(url.Values)}
	pathNames, queryNames := make(map[string]bool), make(map[string]bool)
	for _, parameter := range op.Parameters {
		var values map[string]json.RawMessage
		switch parameter.In {
		case "path":
			values = in.PathParams
			pathNames[parameter.Name] = true
		case "query":
			values = in.QueryParams
			queryNames[parameter.Name] = true
		default:
			continue
		}
		raw, exists := values[parameter.Name]
		if !exists {
			if parameter.Required {
				return parameters{}, invalid("missing parameter " + parameter.Name)
			}
			continue
		}
		if parameter.In == "path" {
			text, _, err := scalar(raw)
			if parameter.Schema != nil && parameter.Schema.Type == "integer" {
				text, err = queryValue(raw, parameter.Schema)
			}
			if err != nil || !safeSegment(text) {
				return parameters{}, invalid("invalid path parameter " + parameter.Name + ": use a non-empty scalar without %, ?, #, controls, . or ..")
			}
			result.path = strings.ReplaceAll(result.path, "{"+parameter.Name+"}", url.PathEscape(text))
		} else {
			text, err := queryValue(raw, parameter.Schema)
			if err != nil {
				return parameters{}, invalid("invalid query parameter " + parameter.Name + ": " + err.Error())
			}
			result.query.Set(parameter.Name, text)
		}
	}
	for name := range in.PathParams {
		if !pathNames[name] {
			return parameters{}, invalid("unknown path parameter " + name)
		}
	}
	for name := range in.QueryParams {
		if !queryNames[name] {
			return parameters{}, invalid("unknown query parameter " + name)
		}
	}
	if strings.ContainsAny(result.path, "{}?#") || !strings.HasPrefix(result.path, "/") || strings.HasPrefix(result.path, "//") {
		return parameters{}, invalid("path does not match the operation template")
	}
	return result, nil
}

func safeSegment(text string) bool {
	return strings.TrimSpace(text) != "" && text != "." && text != ".." &&
		!strings.ContainsAny(text, "%?#") && !strings.ContainsFunc(text, unicode.IsControl)
}

func scalar(raw json.RawMessage) (string, string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", "", invalid("expected a string, number or boolean")
	}
	switch trimmed[0] {
	case '"':
		var value string
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return "", "", invalid("expected a valid string")
		}
		return value, "string", nil
	case 't', 'f':
		var value bool
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return "", "", invalid("expected a boolean")
		}
		return strconv.FormatBool(value), "boolean", nil
	default:
		var value json.Number
		if !json.Valid(trimmed) || json.Unmarshal(trimmed, &value) != nil || value == "" || value == "null" {
			return "", "", invalid("expected a string, number or boolean")
		}
		// json.Number retains precision. Path numbers use decimal notation.
		if strings.ContainsAny(string(value), "eE") {
			parts := strings.FieldsFunc(string(value), func(r rune) bool { return r == 'e' || r == 'E' })
			exponent, err := strconv.Atoi(parts[1])
			if err != nil || exponent < -1000 || exponent > 1000 {
				return "", "", invalid("number is outside the supported decimal range")
			}
			mantissa := parts[0]
			sign := ""
			if strings.HasPrefix(mantissa, "-") {
				sign, mantissa = "-", mantissa[1:]
			}
			point := strings.IndexByte(mantissa, '.')
			if point < 0 {
				point = len(mantissa)
			}
			digits := strings.ReplaceAll(mantissa, ".", "")
			point += exponent
			switch {
			case point <= 0:
				return sign + "0." + strings.Repeat("0", -point) + digits, "number", nil
			case point >= len(digits):
				return sign + digits + strings.Repeat("0", point-len(digits)), "number", nil
			default:
				return sign + digits[:point] + "." + digits[point:], "number", nil
			}
		}
		return string(value), "number", nil
	}
}

func queryValue(raw json.RawMessage, schema *apiindex.Schema) (string, error) {
	if schema != nil && schema.Type == "array" {
		var items []json.RawMessage
		if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) || json.Unmarshal(raw, &items) != nil {
			return "", invalid("expected an array")
		}
		texts := make([]string, 0, len(items))
		for _, item := range items {
			text, err := queryValue(item, schema.Items)
			if err != nil {
				return "", err
			}
			texts = append(texts, text)
		}
		return strings.Join(texts, ","), nil
	}
	text, kind, err := scalar(raw)
	if err != nil {
		return "", err
	}
	if schema != nil {
		for _, constraint := range schema.AllOf {
			if _, err := queryValue(raw, constraint); err != nil {
				return "", err
			}
		}
		if len(schema.Enum) > 0 && !schema.OpenEnum {
			matched := false
			for _, choice := range schema.Enum {
				value, valueKind, err := scalar(choice)
				if err != nil || valueKind != kind {
					continue
				}
				if kind == "number" {
					left, leftOK := new(big.Rat).SetString(text)
					right, rightOK := new(big.Rat).SetString(value)
					matched = matched || leftOK && rightOK && left.Cmp(right) == 0
				} else {
					matched = matched || value == text
				}
			}
			if !matched {
				return "", invalid("expected a value from the declared enum")
			}
		}
		if kind == "number" && (schema.Minimum != nil || schema.Maximum != nil) {
			number, ok := new(big.Rat).SetString(text)
			if !ok {
				return "", invalid("expected a number")
			}
			if schema.Minimum != nil && number.Cmp(new(big.Rat).SetFloat64(*schema.Minimum)) < 0 {
				return "", invalid("number is below the minimum")
			}
			if schema.Maximum != nil && number.Cmp(new(big.Rat).SetFloat64(*schema.Maximum)) > 0 {
				return "", invalid("number exceeds the maximum")
			}
		}
		switch schema.Type {
		case "", kind:
			return text, nil
		case "integer":
			number, ok := new(big.Rat).SetString(text)
			if kind == "number" && ok && number.IsInt() {
				integer := number.Num()
				if schema.Format == "int32" && (!integer.IsInt64() || integer.Int64() < -1<<31 || integer.Int64() > 1<<31-1) {
					return "", invalid("integer exceeds int32 range")
				}
				if schema.Format == "int64" && !integer.IsInt64() {
					return "", invalid("integer exceeds int64 range")
				}
				return integer.String(), nil
			}
		default:
		}
		return "", invalid("expected " + schema.Type)
	}
	return text, nil
}
