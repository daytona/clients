// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
	"github.com/getkin/kin-openapi/routers/gorillamux"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var runtimeContractOnce sync.Once
var runtimeContractRouter routers.Router
var runtimeContractErr error

func runtimeContract(t *testing.T) routers.Router {
	t.Helper()
	runtimeContractOnce.Do(func() {
		runtimeContractRouter, runtimeContractErr = loadRuntimeContract()
	})
	require.NoError(t, runtimeContractErr)
	return runtimeContractRouter
}

func loadRuntimeContract() (routers.Router, error) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "contract", "api-openapi.json"))
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	runtimeDownconvert31(document)
	document["openapi"] = "3.0.3"
	delete(document, "webhooks")
	raw, err = json.Marshal(document)
	if err != nil {
		return nil, err
	}
	doc, err := openapi3.NewLoader().LoadFromData(raw)
	if err != nil {
		return nil, err
	}
	doc.Servers = nil
	for _, item := range doc.Paths.Map() {
		item.Servers = nil
	}
	if err := doc.Validate(context.Background(), openapi3.DisableExamplesValidation(), openapi3.DisableSchemaDefaultsValidation()); err != nil {
		return nil, err
	}
	return gorillamux.NewRouter(doc)
}

func validateRuntimeExchange(t *testing.T, router routers.Router, exchange runtimeRequest, reply runtimeReply) {
	t.Helper()
	request := exchange.request.Clone(context.Background())
	request.Body = io.NopCloser(bytes.NewReader(exchange.body))
	route, params, err := router.FindRoute(request)
	if !assert.NoError(t, err) {
		return
	}
	input := &openapi3filter.RequestValidationInput{
		Request: request, PathParams: params, Route: route,
		Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
	}
	assert.NoError(t, openapi3filter.ValidateRequest(context.Background(), input))
	// Redirect and fault-injection responses deliberately sit outside an
	// operation's declared statuses; every declared response is validated.
	if route.Operation.Responses.Status(reply.status) == nil {
		return
	}
	headers := reply.headers.Clone()
	if headers == nil {
		headers = make(map[string][]string)
	}
	headers.Set("Content-Type", "application/json")
	response := &openapi3filter.ResponseValidationInput{
		RequestValidationInput: input, Status: reply.status, Header: headers,
		Options: &openapi3filter.Options{IncludeResponseStatus: true},
	}
	response.SetBodyBytes([]byte(reply.body))
	assert.NoError(t, openapi3filter.ValidateResponse(context.Background(), response))
}

// Keep this conversion aligned with the CLI contract harness: kin-openapi
// validates OpenAPI 3.0 while the published contract uses JSON Schema 2020-12.
func runtimeDownconvert31(value any) {
	switch node := value.(type) {
	case map[string]any:
		if node["x-daytona-open-enum"] == true {
			delete(node, "enum")
		}
		delete(node, "propertyNames")
		if types, ok := node["type"].([]any); ok {
			var rest []any
			nullable := false
			for _, kind := range types {
				if kind == "null" {
					nullable = true
				} else {
					rest = append(rest, kind)
				}
			}
			if len(rest) == 1 {
				node["type"] = rest[0]
				if nullable {
					node["nullable"] = true
				}
			}
		}
		if branches, ok := node["oneOf"].([]any); ok {
			var kept []any
			nullable := false
			for _, branch := range branches {
				if schema, ok := branch.(map[string]any); ok && schema["type"] == "null" {
					nullable = true
					continue
				}
				kept = append(kept, branch)
			}
			if nullable && len(kept) == 1 {
				delete(node, "oneOf")
				if schema, ok := kept[0].(map[string]any); ok {
					if ref, exists := schema["$ref"]; exists {
						node["allOf"] = []any{map[string]any{"$ref": ref}}
					} else {
						for key, child := range schema {
							node[key] = child
						}
					}
				}
				node["nullable"] = true
			} else if nullable {
				node["oneOf"], node["nullable"] = kept, true
			}
		}
		for _, child := range node {
			runtimeDownconvert31(child)
		}
	case []any:
		for _, child := range node {
			runtimeDownconvert31(child)
		}
	}
}
