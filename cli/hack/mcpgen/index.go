// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// classification is the reviewed policy. Replacements names, for a deprecated
// operation that stays in the index, the operation to call in its place.
type classification struct {
	Writes       map[string]string `json:"writes"`
	Excluded     map[string]string `json:"excluded"`
	Replacements map[string]string `json:"replacements"`
	Properties   map[string]string `json:"properties"`
}

type generatedIndex struct {
	Operations []Operation        `json:"operations"`
	Refusals   map[string]string  `json:"refusals"`
	Schemas    map[string]*Schema `json:"schemas,omitempty"`
}

// shareResponses stores each distinct response schema once, keyed by a hash
// of its encoding, and points every operation's statuses at those keys.
func (x *generatedIndex) shareResponses() error {
	x.Schemas = map[string]*Schema{}
	for i := range x.Operations {
		op := &x.Operations[i]
		if len(op.Responses) == 0 {
			continue
		}
		op.ResponseRefs = make(map[string]string, len(op.Responses))
		for status, schema := range op.Responses {
			data, err := json.Marshal(schema)
			if err != nil {
				return fmt.Errorf("encode %s response %s: %w", op.ID, status, err)
			}
			sum := sha256.Sum256(data)
			key := hex.EncodeToString(sum[:8])
			x.Schemas[key] = schema
			op.ResponseRefs[status] = key
		}
	}
	return nil
}

type generator struct {
	doc        document
	review     classification
	unreviewed map[string]bool
}

func (g *generator) index() generatedIndex {
	result := generatedIndex{Operations: []Operation{}, Refusals: g.review.Excluded}
	for _, path := range slices.Sorted(maps.Keys(g.doc.Paths)) {
		item := g.doc.Paths[path]
		for _, method := range slices.Sorted(maps.Keys(item.methods())) {
			raw := item.methods()[method]
			if raw == nil {
				continue
			}
			security := g.doc.Security
			if raw.Security != nil {
				security = *raw.Security
			}
			allowed := workloadSecurity(security)
			if len(allowed) == 0 || g.review.Excluded[raw.ID] != "" {
				continue
			}
			if raw.ID == "" {
				g.unreviewed["operation "+method+" "+path+": missing operationId"] = true
				continue
			}
			op := Operation{
				ID: raw.ID, Method: method, Path: path, Summary: raw.Summary,
				Description: raw.Description, Tags: raw.Tags, Security: allowed,
				Class: "read", Policy: "read", Deprecated: raw.Deprecated,
				Responses: map[string]*Schema{},
			}
			if method != "GET" {
				op.Class = "write"
				op.Policy = g.review.Writes[raw.ID]
				switch op.Policy {
				case "create", "fork", "write":
				default:
					g.unreviewed["operation "+raw.ID+": unclassified write"] = true
					continue
				}
			}
			parameters, supported := g.parameters(item.Parameters, raw)
			if !supported {
				continue
			}
			op.Parameters = parameters
			requestWalker := g.walker(false)
			if raw.RequestBody != nil {
				body, ok := g.resolveBody(*raw.RequestBody, false)
				if !ok {
					g.unreviewed["operation "+raw.ID+": unresolved request body"] = true
					continue
				}
				media, jsonBody := body.Content["application/json"]
				if len(body.Content) > 0 && !jsonBody {
					g.unreviewed["operation "+raw.ID+": non-JSON request body"] = true
					continue
				}
				op.RequestBody = requestWalker.walk(media.Schema, schemaPosition{name: raw.ID + ".request"})
				op.RequestBodyRequired = body.Required
			}
			if raw.ID == "create_macos_sandbox" && op.RequestBody != nil {
				op.RequestBody.Required = slices.Clone(op.RequestBody.Required)
				if !slices.Contains(op.RequestBody.Required, "reservation") {
					op.RequestBody.Required = append(op.RequestBody.Required, "reservation")
					slices.Sort(op.RequestBody.Required)
				}
				if reservation := op.RequestBody.Properties["reservation"]; reservation != nil {
					reservation.Description = "Existing reservation ID required; use list_reservations to find one. Buying a reservation is not permitted."
				}
			}
			responseWalker := g.walker(true)
			for _, status := range slices.Sorted(maps.Keys(raw.Responses)) {
				body, ok := g.resolveBody(raw.Responses[status], true)
				if !ok {
					g.unreviewed["operation "+raw.ID+": unresolved response "+status] = true
					op.Responses[status] = &Schema{Redact: true}
					continue
				}
				if media, ok := body.Content["application/json"]; ok {
					op.Responses[status] = responseWalker.walk(media.Schema, schemaPosition{name: raw.ID + ".response." + status})
				}
			}
			result.Operations = append(result.Operations, op)
		}
	}
	slices.SortFunc(result.Operations, func(a, b Operation) int { return cmp.Compare(a.ID, b.ID) })
	g.reviewDeprecations(result.Operations)
	return result
}

// reviewDeprecations gives each deprecated operation its reviewed
// replacement. The replacement must be an indexed operation of the same
// class that is not itself deprecated and that accepts every credential the
// deprecated one does, so a caller can always use it instead. A deprecated
// operation with no such replacement stays in the index and is reported.
func (g *generator) reviewDeprecations(operations []Operation) {
	indexed := make(map[string]*Operation, len(operations))
	for i := range operations {
		indexed[operations[i].ID] = &operations[i]
	}
	for i := range operations {
		op := &operations[i]
		if !op.Deprecated {
			continue
		}
		name := g.review.Replacements[op.ID]
		if name == "" {
			g.unreviewed["operation "+op.ID+": deprecated without a replacement or an exclusion"] = true
			continue
		}
		replacement := indexed[name]
		if replacement == nil || replacement.Deprecated || replacement.Class != op.Class ||
			slices.ContainsFunc(op.Security, func(scheme string) bool { return !slices.Contains(replacement.Security, scheme) }) {
			g.unreviewed["operation "+op.ID+": replacement "+name+" is not a current "+op.Class+" for the same credentials"] = true
			continue
		}
		op.Replacement = name
	}
}

func (g *generator) walker(response bool) schemaWalker {
	return schemaWalker{
		components: g.doc.Components, review: g.review, unreviewed: g.unreviewed,
		response: response, active: map[*wireSchema]bool{},
	}
}

func workloadSecurity(requirements []map[string][]string) []string {
	allowed := map[string]bool{}
	for _, requirement := range requirements {
		// An AND requirement containing another scheme cannot be satisfied by
		// this server's single workload bearer.
		if len(requirement) != 1 {
			continue
		}
		for scheme := range requirement {
			switch scheme {
			case "api_key", "platform_token":
				allowed[scheme] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(allowed))
}

func (g *generator) parameters(inherited []wireParameter, op *wireOperation) ([]Parameter, bool) {
	merged := map[string]wireParameter{}
	for _, raw := range append(slices.Clone(inherited), op.Parameters...) {
		param, ok := g.resolveParameter(raw)
		if !ok {
			g.unreviewed["operation "+op.ID+": unresolved parameter "+raw.Ref] = true
			return nil, false
		}
		merged[param.In+":"+param.Name] = param
	}
	var result []Parameter
	walker := g.walker(false)
	for _, key := range slices.Sorted(maps.Keys(merged)) {
		param := merged[key]
		if param.In == "header" && param.Required &&
			!strings.EqualFold(param.Name, "If-Match") && !strings.EqualFold(param.Name, "Idempotency-Key") {
			g.unreviewed["operation "+op.ID+": required header "+param.Name] = true
			return nil, false
		}
		if param.In == "cookie" && param.Required {
			g.unreviewed["operation "+op.ID+": required cookie "+param.Name] = true
			return nil, false
		}
		description := short(param.Description)
		switch {
		case param.In == "header" && strings.EqualFold(param.Name, "If-Match"):
			description = "Pass if_match with the etag from an earlier daytona_api_read of this resource."
		case param.In == "header" && strings.EqualFold(param.Name, "Idempotency-Key"):
			description = "Automatically generated by daytona_api_write; do not supply this header."
		case param.Name == "timeout_ms" || param.Name == "wait_seconds":
			description = short("Bounded by the tool call's remaining time. " + description)
		}
		result = append(result, Parameter{
			Name: param.Name, In: param.In, Required: param.Required,
			Description: description, Schema: walker.walk(param.Schema, schemaPosition{name: op.ID + "." + param.Name}),
		})
	}
	return result, true
}

func (g *generator) resolveParameter(raw wireParameter) (wireParameter, bool) {
	for range 128 {
		if raw.Ref == "" {
			return raw, true
		}
		name, ok := strings.CutPrefix(raw.Ref, "#/components/parameters/")
		if !ok {
			return wireParameter{}, false
		}
		raw, ok = g.doc.Components.Parameters[unescapePointer(name)]
		if !ok {
			return wireParameter{}, false
		}
	}
	return wireParameter{}, false
}

func (g *generator) resolveBody(raw wireBody, response bool) (wireBody, bool) {
	prefix, bodies := "#/components/requestBodies/", g.doc.Components.RequestBodies
	if response {
		prefix, bodies = "#/components/responses/", g.doc.Components.Responses
	}
	for range 128 {
		if raw.Ref == "" {
			return raw, true
		}
		name, ok := strings.CutPrefix(raw.Ref, prefix)
		if !ok {
			return wireBody{}, false
		}
		raw, ok = bodies[unescapePointer(name)]
		if !ok {
			return wireBody{}, false
		}
	}
	return wireBody{}, false
}
