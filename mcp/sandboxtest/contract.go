// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

// The subset ships with the module, which may be installed without contract/.
// Its executable fields are compared with the full contract by contract_test.go.
//
//go:embed contract.json
var embeddedContract []byte

//go:embed process_contract.json
var embeddedProcessContract []byte

var compiledContract struct {
	sync.Mutex
	value *contract
}

func defaultContract(t testing.TB) *contract {
	t.Helper()
	compiledContract.Lock()
	defer compiledContract.Unlock()
	if compiledContract.value == nil {
		compiledContract.value = loadContract(t, embeddedContract)
	}
	return compiledContract.value
}

type contract struct {
	Paths      map[string]map[string]operation `json:"paths"`
	Components struct {
		Schemas map[string]json.RawMessage `json:"schemas"`
	} `json:"components"`
	responses map[string]map[int]responseContract
	queries   map[string]map[string]queryContract
	bodies    map[string]*jsonschema.Resolved
	envelope  *jsonschema.Resolved
}

type operation struct {
	Parameters  []parameter                 `json:"parameters"`
	RequestBody requestBody                 `json:"requestBody"`
	Responses   map[string]responseContents `json:"responses"`
}

type parameter struct {
	Name     string          `json:"name"`
	In       string          `json:"in"`
	Required bool            `json:"required"`
	Schema   json.RawMessage `json:"schema"`
}

type requestBody struct {
	Content  map[string]mediaSchema `json:"content"`
	Required bool                   `json:"required"`
}

type responseContents struct {
	Content map[string]mediaSchema `json:"content"`
}

type mediaSchema struct {
	Schema json.RawMessage `json:"schema"`
}

type responseContract struct {
	media map[string]*jsonschema.Resolved
}

type queryContract struct {
	kind     string
	required bool
	schema   *jsonschema.Resolved
}

func loadContract(t testing.TB, data []byte) *contract {
	t.Helper()
	var c contract
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatalf("decode daemon contract: %v", err)
	}
	var processes contract
	if err := json.Unmarshal(embeddedProcessContract, &processes); err != nil {
		t.Fatalf("decode process contract: %v", err)
	}
	for path, methods := range processes.Paths {
		c.Paths[path] = methods
	}
	for name, schema := range processes.Components.Schemas {
		c.Components.Schemas[name] = schema
	}
	c.responses = make(map[string]map[int]responseContract)
	c.queries = make(map[string]map[string]queryContract)
	c.bodies = make(map[string]*jsonschema.Resolved)
	c.envelope = c.compile(t, json.RawMessage(`{"$ref":"#/components/schemas/ErrorEnvelope"}`))
	for path, methods := range c.Paths {
		for method, op := range methods {
			statuses := make(map[int]responseContract)
			for status, response := range op.Responses {
				code, err := strconv.Atoi(status)
				if err != nil {
					t.Fatalf("contract response status: %v", err)
				}
				rule := responseContract{media: make(map[string]*jsonschema.Resolved)}
				for media, body := range response.Content {
					rule.media[media] = nil
					if len(body.Schema) > 0 {
						rule.media[media] = c.compile(t, body.Schema)
					}
				}
				statuses[code] = rule
			}
			key := strings.ToUpper(method) + " " + path
			c.responses[key] = statuses
			c.prepareRequest(t, key, op)
		}
	}
	return &c
}

func (c *contract) prepareRequest(t testing.TB, key string, op operation) {
	t.Helper()
	c.queries[key] = make(map[string]queryContract)
	for _, param := range op.Parameters {
		if param.In != "query" {
			continue
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(param.Schema, &schema); err != nil {
			t.Fatalf("decode query schema: %v", err)
		}
		c.queries[key][param.Name] = queryContract{
			kind: schema.Type, required: param.Required, schema: c.compile(t, param.Schema),
		}
	}
	if body, ok := op.RequestBody.Content["application/json"]; ok {
		c.bodies[key] = c.compile(t, body.Schema)
	}
}

func (c *contract) compile(t testing.TB, raw json.RawMessage) *jsonschema.Resolved {
	t.Helper()
	var schema jsonschema.Schema
	localRefs := bytes.ReplaceAll(raw, []byte("#/components/schemas/"), []byte("#/$defs/"))
	if err := json.Unmarshal(localRefs, &schema); err != nil {
		t.Fatalf("decode response schema: %v", err)
	}
	schema.Defs = make(map[string]*jsonschema.Schema, len(c.Components.Schemas))
	for name, definition := range c.Components.Schemas {
		var def jsonschema.Schema
		localDefinition := bytes.ReplaceAll(definition, []byte("#/components/schemas/"), []byte("#/$defs/"))
		if err := json.Unmarshal(localDefinition, &def); err != nil {
			t.Fatalf("decode %s schema: %v", name, err)
		}
		schema.Defs[name] = &def
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatalf("resolve response schema: %v", err)
	}
	return resolved
}
