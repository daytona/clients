// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
)

// searchSchema renders the index's compact internal projection as standard JSON
// Schema. Internal filtering flags are deliberately not exposed as keywords.
type searchSchema struct {
	Types                []string                 `json:"type,omitempty"`
	Format               string                   `json:"format,omitempty"`
	Description          string                   `json:"description,omitempty"`
	Properties           map[string]*searchSchema `json:"properties,omitempty"`
	Items                *searchSchema            `json:"items,omitempty"`
	AdditionalProperties json.RawMessage          `json:"additionalProperties,omitempty"`
	Required             []string                 `json:"required,omitempty"`
	Enum                 []json.RawMessage        `json:"enum,omitempty"`
	Examples             []json.RawMessage        `json:"examples,omitempty"`
	Minimum              *float64                 `json:"minimum,omitempty"`
	Maximum              *float64                 `json:"maximum,omitempty"`
	ExclusiveMinimum     json.RawMessage          `json:"exclusiveMinimum,omitempty"`
	ExclusiveMaximum     json.RawMessage          `json:"exclusiveMaximum,omitempty"`
	MinLength            *int                     `json:"minLength,omitempty"`
	MaxLength            *int                     `json:"maxLength,omitempty"`
	MinItems             *int                     `json:"minItems,omitempty"`
	MaxItems             *int                     `json:"maxItems,omitempty"`
	MinProperties        *int                     `json:"minProperties,omitempty"`
	MaxProperties        *int                     `json:"maxProperties,omitempty"`
	Pattern              string                   `json:"pattern,omitempty"`
	UniqueItems          bool                     `json:"uniqueItems,omitempty"`
	Default              json.RawMessage          `json:"default,omitempty"`
	ReadOnly             bool                     `json:"readOnly,omitempty"`
	AnyOf                []*searchSchema          `json:"anyOf,omitempty"`
	OneOf                []*searchSchema          `json:"oneOf,omitempty"`
	AllOf                []*searchSchema          `json:"allOf,omitempty"`
}

func renderSchema(schema *apiindex.Schema) (json.RawMessage, error) {
	if schema == nil {
		return json.RawMessage("{}"), nil
	}
	projection, err := projectSchema(schema)
	if err != nil {
		return nil, err
	}
	return json.Marshal(projection)
}

func projectSchema(schema *apiindex.Schema) (*searchSchema, error) {
	if schema == nil {
		return nil, nil
	}
	result := &searchSchema{Format: schema.Format, Description: schema.Description,
		Required: schema.Required, Enum: schema.Enum,
		Minimum: schema.Minimum, Maximum: schema.Maximum,
		ExclusiveMinimum: schema.ExclusiveMinimum, ExclusiveMaximum: schema.ExclusiveMaximum,
		MinLength: schema.MinLength, MaxLength: schema.MaxLength,
		MinItems: schema.MinItems, MaxItems: schema.MaxItems,
		MinProperties: schema.MinProperties, MaxProperties: schema.MaxProperties,
		Pattern: schema.Pattern, UniqueItems: schema.UniqueItems, Default: schema.Default, ReadOnly: schema.ReadOnly}
	if schema.OpenEnum {
		result.Examples, result.Enum = result.Enum, nil
	}
	if schema.Type != "" {
		result.Types = []string{schema.Type}
		if schema.Nullable && schema.Type != "null" {
			result.Types = append(result.Types, "null")
		}
	}
	if len(schema.Properties) > 0 {
		result.Properties = make(map[string]*searchSchema, len(schema.Properties))
	}
	for key, property := range schema.Properties {
		child, err := projectSchema(property)
		if err != nil {
			return nil, err
		}
		result.Properties[key] = child
	}
	var err error
	result.Items, err = projectSchema(schema.Items)
	if err != nil {
		return nil, err
	}
	if schema.AdditionalProperties != nil {
		result.AdditionalProperties, err = renderSchema(schema.AdditionalProperties)
		if err != nil {
			return nil, err
		}
	} else if schema.Open {
		result.AdditionalProperties = json.RawMessage("true")
	} else if schema.Type == "object" || len(schema.Properties) > 0 {
		result.AdditionalProperties = json.RawMessage("false")
	}
	for _, pair := range []struct {
		source []*apiindex.Schema
		target *[]*searchSchema
	}{{schema.AnyOf, &result.AnyOf}, {schema.OneOf, &result.OneOf}, {schema.AllOf, &result.AllOf}} {
		for _, branch := range pair.source {
			child, err := projectSchema(branch)
			if err != nil {
				return nil, err
			}
			*pair.target = append(*pair.target, child)
		}
	}
	return result, nil
}
