// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SearchOperation is one result. Replacement is set on an operation the API
// is retiring and names the operation to call in its place.
type SearchOperation struct {
	Operation           string            `json:"operation"`
	Method              string            `json:"method"`
	Path                string            `json:"path"`
	Summary             string            `json:"summary"`
	Tool                string            `json:"tool"`
	Available           bool              `json:"available"`
	Replacement         string            `json:"replacement,omitempty"`
	Parameters          []SearchParameter `json:"parameters"`
	RequestBody         json.RawMessage   `json:"request_body,omitempty"`
	RequestBodyRequired bool              `json:"request_body_required,omitempty"`
}

type SearchParameter struct {
	Name        string          `json:"name"`
	In          string          `json:"in"`
	Description string          `json:"description,omitempty"`
	Required    bool            `json:"required"`
	Schema      json.RawMessage `json:"schema"`
}

type SearchOutput struct {
	Operations []SearchOperation `json:"operations"`
}

type executor struct {
	deps       Deps
	operations []apiindex.Operation
}

func (e executor) allowed(op apiindex.Operation) bool {
	security := "platform_token"
	if e.deps.CredentialKind() == "api_key" {
		security = "api_key"
	}
	return slices.Contains(op.Security, security)
}

// replacement names the operation to call in place of a deprecated one, or ""
// when there is none this credential can call.
func (e executor) replacement(op apiindex.Operation) string {
	for _, candidate := range e.operations {
		if candidate.ID == op.Replacement && e.allowed(candidate) {
			return candidate.ID
		}
	}
	return ""
}

// replaced returns the deprecated operations this credential can call that
// name op as their replacement.
func (e executor) replaced(op apiindex.Operation) []apiindex.Operation {
	var result []apiindex.Operation
	for _, old := range e.operations {
		if old.Replacement == op.ID && e.allowed(old) {
			result = append(result, old)
		}
	}
	return result
}

func (e executor) search(_ context.Context, _ *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
	if n := utf8.RuneCountInString(in.Query); n < 1 || n > 256 || strings.TrimSpace(in.Query) == "" {
		return failure[SearchOutput](invalid("query must contain 1 to 256 characters"))
	}
	if in.Limit == 0 {
		in.Limit = 5
	}
	if in.Limit < 1 || in.Limit > 10 {
		return failure[SearchOutput](invalid("limit must be between 1 and 10"))
	}
	type ranked struct {
		op    apiindex.Operation
		score int
		// size is the name length that orders operations of one score.
		size int
	}
	query := words(in.Query)
	var matches []ranked
	for _, op := range e.operations {
		if !e.allowed(op) {
			continue
		}
		score, size := rank(op, query), len(op.ID)
		// A replacement answers every query its deprecated operation does,
		// so it ranks where the better placed of the two would.
		for _, old := range e.replaced(op) {
			if s, n := rank(old, query), len(old.ID); s > score || s == score && n < size {
				score, size = s, n
			}
		}
		if score > 0 {
			matches = append(matches, ranked{op, score, size})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].score != matches[j].score {
			return matches[i].score > matches[j].score
		}
		// A deprecated operation follows the others of its score, so its
		// replacement comes first: "list images" is search_images.
		if matches[i].op.Deprecated != matches[j].op.Deprecated {
			return matches[j].op.Deprecated
		}
		// Then the operation whose name the query covers more of wins:
		// "get image" is get_image before get_image_build_logs_url.
		if matches[i].size != matches[j].size {
			return matches[i].size < matches[j].size
		}
		return matches[i].op.ID < matches[j].op.ID
	})
	out := SearchOutput{Operations: []SearchOperation{}}
	for _, match := range matches[:min(in.Limit, len(matches))] {
		op := match.op
		name := "daytona_api_" + op.Class
		candidate := SearchOperation{Operation: op.ID, Method: op.Method, Path: op.Path,
			Summary: op.Summary, Tool: name, Available: op.Class == "read" || e.deps.WritesEnabled(),
			Replacement: e.replacement(op), RequestBodyRequired: op.RequestBodyRequired,
			Parameters: []SearchParameter{}}
		if op.RequestBody != nil {
			var err error
			candidate.RequestBody, err = renderSchema(op.RequestBody)
			if err != nil {
				return failure[SearchOutput](err)
			}
		}
		for _, p := range op.Parameters {
			if p.In == "header" && strings.EqualFold(p.Name, "Idempotency-Key") {
				continue
			}
			schema, err := renderSchema(p.Schema)
			if err != nil {
				return failure[SearchOutput](err)
			}
			parameter := SearchParameter{Name: p.Name, In: p.In, Description: p.Description, Required: p.Required, Schema: schema}
			if p.In == "header" && strings.EqualFold(p.Name, "If-Match") {
				parameter.Name, parameter.In = "if_match", "input"
				parameter.Description = "Read the resource with daytona_api_read first, then pass its etag as if_match."
			}
			candidate.Parameters = append(candidate.Parameters, parameter)
		}
		out.Operations = append(out.Operations, candidate)
		data, err := json.Marshal(out)
		if err != nil {
			return failure[SearchOutput](err)
		}
		if utf8.RuneCount(data) > 20000 {
			out.Operations = out.Operations[:len(out.Operations)-1]
			break
		}
	}
	return nil, out, nil
}

func words(s string) []string {
	parts := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "a", "an", "the", "s", "of", "to", "from":
			continue
		default:
			if len(part) > 3 {
				part = strings.TrimSuffix(part, "s")
			}
			result = append(result, part)
		}
	}
	return result
}

func rank(op apiindex.Operation, query []string) int {
	id, summary := strings.Join(words(op.ID), " "), strings.Join(words(op.Summary), " ")
	other := strings.Join(words(op.Description+" "+op.Path+" "+strings.Join(op.Tags, " ")+" "+fieldNames(op.RequestBody)), " ")
	score := 0
	for _, word := range query {
		switch {
		case strings.Contains(id, word):
			score += 12
		case strings.Contains(summary, word):
			score += 8
		case strings.Contains(other, word):
			score += 2
		}
	}
	// These map model vocabulary to the contract's field names, without
	// adding aliases to the public operation index.
	for _, word := range query {
		switch word {
		case "extend", "lifetime":
			if op.ID == "update_sandbox_lifecycle_policy" {
				score += 24
			}
		case "public":
			if op.ID == "set_sandbox_port" {
				score += 24
			}
		case "mount":
			if op.ID == "create_sandbox" {
				score += 24
			}
		}
	}
	return score
}

func fieldNames(schema *apiindex.Schema) string {
	if schema == nil {
		return ""
	}
	var names []string
	for key, child := range schema.Properties {
		names = append(names, key, fieldNames(child))
	}
	for _, branches := range [][]*apiindex.Schema{schema.OneOf, schema.AnyOf, schema.AllOf} {
		for _, child := range branches {
			names = append(names, fieldNames(child))
		}
	}
	names = append(names, fieldNames(schema.Items))
	sort.Strings(names)
	return strings.Join(names, " ")
}
