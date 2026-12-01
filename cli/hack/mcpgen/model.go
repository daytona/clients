// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import "encoding/json"

// Operation describes one reviewed API operation.
type Operation struct {
	ID          string             `json:"operation"`
	Method      string             `json:"method"`
	Path        string             `json:"path"`
	Summary     string             `json:"summary"`
	Description string             `json:"description,omitempty"`
	Tags        []string           `json:"tags,omitempty"`
	Security    []string           `json:"security"`
	Class       string             `json:"class"`
	Policy      string             `json:"policy"`
	Parameters  []Parameter        `json:"parameters,omitempty"`
	RequestBody *Schema            `json:"request_body,omitempty"`
	Responses   map[string]*Schema `json:"responses,omitempty"`
}

// Parameter preserves the wire name and location.
type Parameter struct {
	Name        string  `json:"name"`
	In          string  `json:"in"`
	Description string  `json:"description,omitempty"`
	Required    bool    `json:"required"`
	Schema      *Schema `json:"schema,omitempty"`
}

// Schema is a resolved schema projection. Open permits undeclared map keys.
// Redact takes precedence over every other field, including composition.
type Schema struct {
	Type                 string             `json:"type,omitempty"`
	Format               string             `json:"format,omitempty"`
	Description          string             `json:"description,omitempty"`
	Properties           map[string]*Schema `json:"properties,omitempty"`
	Items                *Schema            `json:"items,omitempty"`
	AdditionalProperties *Schema            `json:"additional_properties,omitempty"`
	Open                 bool               `json:"open,omitempty"`
	Required             []string           `json:"required,omitempty"`
	Enum                 []json.RawMessage  `json:"enum,omitempty"`
	AnyOf                []*Schema          `json:"any_of,omitempty"`
	OneOf                []*Schema          `json:"one_of,omitempty"`
	AllOf                []*Schema          `json:"all_of,omitempty"`
	Redact               bool               `json:"redact,omitempty"`
	WriteOnly            bool               `json:"write_only,omitempty"`
	Nullable             bool               `json:"nullable,omitempty"`
	Minimum              *float64           `json:"minimum,omitempty"`
	Maximum              *float64           `json:"maximum,omitempty"`
	ExclusiveMinimum     json.RawMessage    `json:"exclusive_minimum,omitempty"`
	ExclusiveMaximum     json.RawMessage    `json:"exclusive_maximum,omitempty"`
	MinLength            *int               `json:"min_length,omitempty"`
	MaxLength            *int               `json:"max_length,omitempty"`
	MinItems             *int               `json:"min_items,omitempty"`
	MaxItems             *int               `json:"max_items,omitempty"`
	MinProperties        *int               `json:"min_properties,omitempty"`
	MaxProperties        *int               `json:"max_properties,omitempty"`
	Pattern              string             `json:"pattern,omitempty"`
	UniqueItems          bool               `json:"unique_items,omitempty"`
	Default              json.RawMessage    `json:"default,omitempty"`
	ReadOnly             bool               `json:"read_only,omitempty"`
	OpenEnum             bool               `json:"open_enum,omitempty"`
}
