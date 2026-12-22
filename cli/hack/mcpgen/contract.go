// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const maxInputBytes = 32 << 20

var errInput = errors.New("invalid generator input")

type document struct {
	OpenAPI string `json:"openapi"`
	Info    struct {
		Title   string `json:"title"`
		Version string `json:"version"`
	} `json:"info"`
	Paths      map[string]pathItem   `json:"paths"`
	Security   []map[string][]string `json:"security"`
	Components components            `json:"components"`
}

func (d document) validate() error {
	if !strings.HasPrefix(d.OpenAPI, "3.") || d.Info.Title == "" || d.Info.Version == "" || d.Paths == nil {
		return fmt.Errorf("OpenAPI 3 contract requires info.title, info.version and paths: %w", errInput)
	}
	return nil
}

type components struct {
	Schemas       map[string]*wireSchema   `json:"schemas"`
	Parameters    map[string]wireParameter `json:"parameters"`
	RequestBodies map[string]wireBody      `json:"requestBodies"`
	Responses     map[string]wireBody      `json:"responses"`
}

// Path items have fixed HTTP methods; other OpenAPI keys cannot become tools.
type pathItem struct {
	Parameters []wireParameter `json:"parameters"`
	Get        *wireOperation  `json:"get"`
	Post       *wireOperation  `json:"post"`
	Put        *wireOperation  `json:"put"`
	Patch      *wireOperation  `json:"patch"`
	Delete     *wireOperation  `json:"delete"`
	Head       *wireOperation  `json:"head"`
	Options    *wireOperation  `json:"options"`
	Trace      *wireOperation  `json:"trace"`
}

func (p pathItem) methods() map[string]*wireOperation {
	return map[string]*wireOperation{
		"GET": p.Get, "POST": p.Post, "PUT": p.Put, "PATCH": p.Patch,
		"DELETE": p.Delete, "HEAD": p.Head, "OPTIONS": p.Options, "TRACE": p.Trace,
	}
}

type wireOperation struct {
	ID          string                 `json:"operationId"`
	Summary     string                 `json:"summary"`
	Description string                 `json:"description"`
	Tags        []string               `json:"tags"`
	Deprecated  bool                   `json:"deprecated"`
	Security    *[]map[string][]string `json:"security"`
	Parameters  []wireParameter        `json:"parameters"`
	RequestBody *wireBody              `json:"requestBody"`
	Responses   map[string]wireBody    `json:"responses"`
}

type wireParameter struct {
	Ref         string      `json:"$ref"`
	Name        string      `json:"name"`
	In          string      `json:"in"`
	Description string      `json:"description"`
	Required    bool        `json:"required"`
	Schema      *wireSchema `json:"schema"`
}

// Request bodies and responses share the content field.
type wireBody struct {
	Ref      string               `json:"$ref"`
	Required bool                 `json:"required"`
	Content  map[string]mediaType `json:"content"`
}

type mediaType struct {
	Schema *wireSchema `json:"schema"`
}

type wireSchema struct {
	Ref                  string                 `json:"$ref"`
	Type                 json.RawMessage        `json:"type"`
	Format               string                 `json:"format"`
	Description          string                 `json:"description"`
	Properties           map[string]*wireSchema `json:"properties"`
	Items                *wireSchema            `json:"items"`
	AdditionalProperties json.RawMessage        `json:"additionalProperties"`
	Required             []string               `json:"required"`
	Enum                 []json.RawMessage      `json:"enum"`
	AnyOf                []*wireSchema          `json:"anyOf"`
	OneOf                []*wireSchema          `json:"oneOf"`
	AllOf                []*wireSchema          `json:"allOf"`
	Nullable             bool                   `json:"nullable"`
	WriteOnly            bool                   `json:"writeOnly"`
	Minimum              *float64               `json:"minimum"`
	Maximum              *float64               `json:"maximum"`
	ExclusiveMinimum     json.RawMessage        `json:"exclusiveMinimum"`
	ExclusiveMaximum     json.RawMessage        `json:"exclusiveMaximum"`
	MinLength            *int                   `json:"minLength"`
	MaxLength            *int                   `json:"maxLength"`
	MinItems             *int                   `json:"minItems"`
	MaxItems             *int                   `json:"maxItems"`
	MinProperties        *int                   `json:"minProperties"`
	MaxProperties        *int                   `json:"maxProperties"`
	Pattern              string                 `json:"pattern"`
	UniqueItems          bool                   `json:"uniqueItems"`
	Default              json.RawMessage        `json:"default"`
	ReadOnly             bool                   `json:"readOnly"`
	OpenEnum             bool                   `json:"x-daytona-open-enum"`
}

func readJSON[T any](path string) (result T, err error) {
	file, err := os.Open(path)
	if err != nil {
		return result, fmt.Errorf("open %s: %w", path, err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	data, err := io.ReadAll(io.LimitReader(file, maxInputBytes+1))
	if err != nil {
		return result, fmt.Errorf("read %s: %w", path, err)
	}
	if len(data) > maxInputBytes {
		return result, fmt.Errorf("%s exceeds %d bytes: %w", path, maxInputBytes, errInput)
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return result, fmt.Errorf("decode %s: %w", path, err)
	}
	return result, nil
}
