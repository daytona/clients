// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/stretchr/testify/require"
)

func filteredFixture(t *testing.T, input string, schema *apiindex.Schema) Response {
	t.Helper()
	resp := &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(input)),
	}
	t.Cleanup(func() { require.NoError(t, resp.Body.Close()) })
	out, err := readResponse(resp, apiindex.Operation{Responses: map[string]*apiindex.Schema{"200": schema}})
	require.NoError(t, err)
	return out
}

func TestFilterDropsUndeclaredPropertiesAtEveryDepth(t *testing.T) {
	// Given
	item := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{"name": {Type: "string"}}}
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"nested": item, "items": {Type: "array", Items: item},
	}}
	// When
	out := filteredFixture(t, `{"unknown":1,"nested":{"name":"a","unknown":2},"items":[{"name":"b","unknown":3}]}`, schema)
	// Then
	require.JSONEq(t, `{"nested":{"name":"a"},"items":[{"name":"b"}]}`, string(out.Body))
	require.Equal(t, 3, out.OmittedProperties)
	require.NotEmpty(t, out.Notes)
}

func TestFilterRedactsOpenMapsRecursively(t *testing.T) {
	// Given
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"labels": {Type: "object", Open: true},
	}}
	// When
	out := filteredFixture(t, `{"labels":{"owner":"ok","API_TOKEN":"hidden","nested":[{"Password":"hidden","safe":true}],"bucket":{"secret_value":"hidden","count":1}}}`, schema)
	// Then
	require.JSONEq(t, `{"labels":{"owner":"ok","API_TOKEN":"[redacted]","nested":[{"Password":"[redacted]","safe":true}],"bucket":{"secret_value":"[redacted]","count":1}}}`, string(out.Body))
	require.Zero(t, out.OmittedProperties)
}

func TestFilterHonorsNeutralCredentialMarkers(t *testing.T) {
	// Given
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"neutral_write_only": {Type: "string", WriteOnly: true},
		"neutral_password":   {Type: "string", Format: "password"},
		"toolbox_proxy_url":  {Type: "string"},
	}}
	// When
	out := filteredFixture(t, `{"neutral_write_only":"hidden","neutral_password":"hidden","toolbox_proxy_url":"https://example.com"}`, schema)
	// Then
	require.JSONEq(t, `{"neutral_write_only":"[redacted]","neutral_password":"[redacted]","toolbox_proxy_url":"https://example.com"}`, string(out.Body))
}

func TestFilterSelectsDiscriminatedUnionAlternatives(t *testing.T) {
	// Given
	public := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: []json.RawMessage{json.RawMessage(`"public"`)}}, "value": {Type: "string"},
	}}
	private := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: []json.RawMessage{json.RawMessage(`"private"`)}}, "value": {Type: "string", Redact: true},
	}}
	for _, field := range []string{"anyOf", "oneOf", "allOf"} {
		t.Run(field, func(t *testing.T) {
			// Given
			var schema *apiindex.Schema
			switch field {
			case "anyOf":
				schema = &apiindex.Schema{AnyOf: []*apiindex.Schema{public, private}}
			case "oneOf":
				schema = &apiindex.Schema{OneOf: []*apiindex.Schema{public, private}}
			case "allOf":
				schema = &apiindex.Schema{AllOf: []*apiindex.Schema{{OneOf: []*apiindex.Schema{public, private}}}}
			}
			// When
			out := filteredFixture(t, `{"kind":"private","value":"hidden","extra":1}`, schema)
			// Then
			require.JSONEq(t, `{"kind":"private","value":"[redacted]"}`, string(out.Body))
			require.Equal(t, 1, out.OmittedProperties)
		})
	}
}

func TestFilterKeepsAResponseWhoseOpenEnumValueIsNew(t *testing.T) {
	// Given: alternatives told apart by an open enum, and a response with a
	// value neither lists.
	open := func(value string) []json.RawMessage { return []json.RawMessage{json.RawMessage(`"` + value + `"`)} }
	public := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: open("public"), OpenEnum: true}, "value": {Type: "string"},
	}}
	private := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: open("private"), OpenEnum: true}, "value": {Type: "string", Redact: true},
		"region": {Type: "string"},
	}}
	schema := &apiindex.Schema{OneOf: []*apiindex.Schema{public, private}}
	// When
	out := filteredFixture(t, `{"kind":"shared","value":"maybe","region":"r1","extra":1}`, schema)
	// Then: the declared fields stay, as the alternatives combine, and
	// redaction still wins.
	require.JSONEq(t, `{"kind":"shared","value":"[redacted]","region":"r1"}`, string(out.Body))
	require.Equal(t, 1, out.OmittedProperties)
}

func TestFilterRedactsWhenANewOpenEnumValueCouldBelongToARedactingAlternative(t *testing.T) {
	// Given: a broad alternative with no discriminator beside one told apart by
	// an open enum that redacts its value.
	open := func(value string) []json.RawMessage { return []json.RawMessage{json.RawMessage(`"` + value + `"`)} }
	broad := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string"}, "value": {Type: "string"},
	}}
	private := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: open("private"), OpenEnum: true}, "value": {Type: "string", Redact: true},
	}}
	schema := &apiindex.Schema{OneOf: []*apiindex.Schema{broad, private}}
	for name, tc := range map[string]struct{ input, want string }{
		"value no alternative lists": {`{"kind":"newer","value":"secret"}`, `{"kind":"newer","value":"[redacted]"}`},
		"value the open enum lists":  {`{"kind":"private","value":"secret"}`, `{"kind":"private","value":"[redacted]"}`},
	} {
		t.Run(name, func(t *testing.T) {
			// When
			out := filteredFixture(t, tc.input, schema)
			// Then: the value could belong to the redacting alternative, so
			// redaction wins.
			require.JSONEq(t, tc.want, string(out.Body))
		})
	}
}

func TestFilterRedactsForEveryAlternativeANewOpenEnumValueCouldBelongTo(t *testing.T) {
	open := func(value string) []json.RawMessage { return []json.RawMessage{json.RawMessage(`"` + value + `"`)} }
	untagged := &apiindex.Schema{Type: "object", Open: true, Properties: map[string]*apiindex.Schema{"type": {Type: "string"}}}
	tagged := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"type": {Type: "string", Enum: open("s3"), OpenEnum: true}, "status": {Type: "string", Enum: open("ok"), OpenEnum: true},
		"blob": {Type: "string", Redact: true},
	}}
	byKind := &apiindex.Schema{Type: "object", Open: true, Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: open("a"), OpenEnum: true},
	}}
	byStatus := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"status": {Type: "string", Enum: open("ok"), OpenEnum: true}, "blob": {Type: "string", Redact: true},
	}}
	for name, tc := range map[string]struct {
		schema *apiindex.Schema
		input  string
	}{
		"new value beside an untagged sibling":           {&apiindex.Schema{OneOf: []*apiindex.Schema{tagged, untagged}}, `{"type":"gcs","status":"ok","blob":"secret"}`},
		"listed value with a new field beside a sibling": {&apiindex.Schema{OneOf: []*apiindex.Schema{tagged, untagged}}, `{"type":"s3","status":"degraded","blob":"secret"}`},
		"alternatives told apart by different fields":    {&apiindex.Schema{OneOf: []*apiindex.Schema{byKind, byStatus}}, `{"kind":"a","status":"new","blob":"secret"}`},
	} {
		t.Run(name, func(t *testing.T) {
			// When
			out := filteredFixture(t, tc.input, tc.schema)
			// Then: the response could belong to the redacting alternative,
			// since no alternative lists its new value, so redaction wins.
			require.NotContains(t, string(out.Body), "secret", string(out.Body))
			require.Contains(t, string(out.Body), `"blob":"[redacted]"`)
		})
	}
}

func TestFilterLetsAListedOpenEnumValueNarrowWhatIsKeptButNotWhatIsRedacted(t *testing.T) {
	// Given: alternatives told apart by an open enum, one of them an open
	// object that keeps undeclared fields and redacts a field the other keeps.
	open := func(value string) []json.RawMessage { return []json.RawMessage{json.RawMessage(`"` + value + `"`)} }
	public := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: open("public"), OpenEnum: true}, "value": {Type: "string"},
	}}
	private := &apiindex.Schema{Type: "object", Open: true, Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: open("private"), OpenEnum: true}, "value": {Type: "string", Redact: true},
	}}
	schema := &apiindex.Schema{OneOf: []*apiindex.Schema{public, private}}
	// When: the value is one the first alternative lists.
	out := filteredFixture(t, `{"kind":"public","value":"v","auth":"opaque"}`, schema)
	// Then: only that alternative's declarations are kept, so the undeclared
	// field is dropped as with a closed enum, while the other alternative,
	// whose open enum may have gained the value, still redacts.
	require.JSONEq(t, `{"kind":"public","value":"[redacted]"}`, string(out.Body))
	require.Equal(t, 1, out.OmittedProperties)
}

func TestFilterRedactsWhenAnOpenEnumGainsAValueASiblingLists(t *testing.T) {
	// Given: alternatives whose open enums share a vocabulary at one property
	// (a, the redacting one, lists "ok"; b lists "ok" and "syncing") and are
	// told apart at another, beside parents that keep undeclared fields, and
	// optionally an untagged open sibling.
	open := func(values ...string) *apiindex.Schema {
		enum := make([]json.RawMessage, len(values))
		for i, value := range values {
			enum[i] = json.RawMessage(`"` + value + `"`)
		}
		return &apiindex.Schema{Type: "string", Enum: enum, OpenEnum: true}
	}
	a := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"type": open("s3"), "status": open("ok"), "blob": {Type: "string", Redact: true},
	}}
	b := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{"type": open("gcs"), "status": open("ok", "syncing")}}
	untagged := &apiindex.Schema{Type: "object", Open: true, Properties: map[string]*apiindex.Schema{"name": {Type: "string"}}}
	for name, alternatives := range map[string][]*apiindex.Schema{"a,b": {a, b}, "a,b,untagged": {a, b, untagged}} {
		for parent, schema := range map[string]*apiindex.Schema{
			"oneOf":             {OneOf: alternatives},
			"anyOf":             {AnyOf: alternatives},
			"open object":       {Type: "object", Open: true, OneOf: alternatives},
			"allOf open object": {AllOf: []*apiindex.Schema{{Type: "object", Open: true}, {OneOf: alternatives}}},
			"allOf map":         {AllOf: []*apiindex.Schema{{Type: "object", Open: true, AdditionalProperties: &apiindex.Schema{Type: "string"}}, {OneOf: alternatives}}},
		} {
			for _, status := range []string{"ok", "syncing", "paused"} {
				t.Run(name+"/"+parent+"/"+status, func(t *testing.T) {
					// When: the response is a's, after a gained the status.
					out := filteredFixture(t, `{"type":"s3","status":"`+status+`","blob":"secret"}`, schema)
					// Then: a's redaction applies, and the declared fields stay.
					require.NotContains(t, string(out.Body), "secret")
					require.Contains(t, string(out.Body), `"blob":"[redacted]"`)
					require.Contains(t, string(out.Body), `"type":"s3"`)
					require.Contains(t, string(out.Body), `"status":"`+status+`"`)
				})
			}
		}
	}
}

func TestFilterReadsAnEnumSchemaSharedByTwoPropertiesAtBoth(t *testing.T) {
	// Given: one open-enum schema describing two properties of an alternative,
	// beside an open alternative that lists another value at one of them.
	shared := &apiindex.Schema{Type: "string", Enum: []json.RawMessage{json.RawMessage(`"v"`)}, OpenEnum: true}
	first := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{"p1": shared, "p2": shared}}
	second := &apiindex.Schema{Type: "object", Open: true, Properties: map[string]*apiindex.Schema{
		"p2": {Type: "string", Enum: []json.RawMessage{json.RawMessage(`"w"`)}, OpenEnum: true},
	}}
	schema := &apiindex.Schema{OneOf: []*apiindex.Schema{first, second}}
	for range 100 {
		// When: both properties carry the value the shared schema lists.
		out := filteredFixture(t, `{"p1":"v","p2":"v","extra":"x"}`, schema)
		// Then: the value counts as listed at both properties every time, so
		// it identifies the first alternative and the undeclared field goes.
		require.JSONEq(t, `{"p1":"v","p2":"v"}`, string(out.Body))
	}
}

func TestListingEndsOnASchemaThatContainsItself(t *testing.T) {
	// Given: an open-enum object schema whose property is itself, and a
	// composition that names itself beside it.
	recursive := &apiindex.Schema{Type: "object", Enum: []json.RawMessage{json.RawMessage(`{}`)}, OpenEnum: true}
	recursive.Properties = map[string]*apiindex.Schema{"self": recursive}
	composed := &apiindex.Schema{Type: "object"}
	composed.OneOf = []*apiindex.Schema{composed, recursive}
	walk := listing{known: make(map[string][]json.RawMessage), seen: make(map[listedAt]bool), branch: make(map[*apiindex.Schema]bool)}
	// When: listing the values the alternatives' open enums name.
	for _, alternative := range []*apiindex.Schema{recursive, composed} {
		walk.add(alternative, "", 0)
	}
	// Then: the walk ends, recording the schema's values once, at the path
	// where it first appears.
	require.Equal(t, map[string][]json.RawMessage{"": {json.RawMessage(`{}`)}}, walk.known)
	require.Empty(t, walk.branch)
}

func TestListingStopsAtTheDeepestPathAResponseCanReach(t *testing.T) {
	// Given: a chain of distinct open-enum object schemas deeper than a
	// response can be.
	root := &apiindex.Schema{Type: "object", Enum: []json.RawMessage{json.RawMessage(`{}`)}, OpenEnum: true}
	for parent, depth := root, 0; depth < maxListingDepth+10; depth++ {
		child := &apiindex.Schema{Type: "object", Enum: []json.RawMessage{json.RawMessage(`{}`)}, OpenEnum: true}
		parent.Properties = map[string]*apiindex.Schema{"next": child}
		parent = child
	}
	walk := listing{known: make(map[string][]json.RawMessage), seen: make(map[listedAt]bool), branch: make(map[*apiindex.Schema]bool)}
	// When
	walk.add(root, "", 0)
	// Then: paths down to the response depth limit are recorded, none deeper.
	require.Len(t, walk.known, maxListingDepth+1)
}

func TestListingKeepsAPropertyNameWithASeparatorApartFromANestedPath(t *testing.T) {
	// Given: a property named "a/b" and a property b nested under a, each
	// listing a different value.
	enum := func(value string) *apiindex.Schema {
		return &apiindex.Schema{Type: "string", Enum: []json.RawMessage{json.RawMessage(`"` + value + `"`)}, OpenEnum: true}
	}
	nested := &apiindex.Schema{Type: "object", Enum: []json.RawMessage{json.RawMessage(`{}`)}, OpenEnum: true,
		Properties: map[string]*apiindex.Schema{"b": enum("nested")}}
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{"a/b": enum("flat"), "a": nested}}
	walk := listing{known: make(map[string][]json.RawMessage), seen: make(map[listedAt]bool), branch: make(map[*apiindex.Schema]bool)}
	// When
	walk.add(schema, "", 0)
	// Then: the two positions keep their own values.
	require.Equal(t, []json.RawMessage{json.RawMessage(`"flat"`)}, walk.known[propertyPath("", "a/b")])
	require.Equal(t, []json.RawMessage{json.RawMessage(`"nested"`)}, walk.known[propertyPath(propertyPath("", "a"), "b")])
}

func TestFilterRedactsBesideASchemaThatContainsItself(t *testing.T) {
	// Given: a recursive open-enum schema beside a redacting alternative.
	recursive := &apiindex.Schema{Type: "object", Enum: []json.RawMessage{json.RawMessage(`{}`)}, OpenEnum: true}
	recursive.Properties = map[string]*apiindex.Schema{"self": recursive}
	redacting := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"kind": {Type: "string", Enum: []json.RawMessage{json.RawMessage(`"k"`)}, OpenEnum: true}, "blob": {Type: "string", Redact: true},
	}}
	schema := &apiindex.Schema{OneOf: []*apiindex.Schema{
		{Type: "object", Properties: map[string]*apiindex.Schema{"node": recursive}}, redacting,
	}}
	// When
	out := filteredFixture(t, `{"node":{"self":{"self":{}}},"kind":"z","blob":"secret"}`, schema)
	// Then
	require.NotContains(t, string(out.Body), "secret")
}

func TestReadResponseRefusesMoreValuesThanTheBudgetBeforeBuildingThem(t *testing.T) {
	// Given: flat arrays of tiny values, at the value budget and one past it
	// (the array itself is one value).
	schema := &apiindex.Schema{Type: "array", Items: &apiindex.Schema{Type: "integer"}}
	read := func(values int) (Response, error) {
		resp := &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader("[" + strings.TrimSuffix(strings.Repeat("0,", values-1), ",") + "]")),
		}
		return readResponse(resp, apiindex.Operation{Responses: map[string]*apiindex.Schema{"200": schema}})
	}
	// When
	_, atLimit := read(responseValueLimit)
	_, pastLimit := read(responseValueLimit + 1)
	// Then: the first is read; the second is refused with the size code.
	require.NoError(t, atLimit)
	var refused *ResponseError
	require.ErrorAs(t, pastLimit, &refused)
	require.Equal(t, "RESPONSE_TOO_LARGE", refused.Code)
}

func TestFilterKeepsOnlyIntegralNumbersInIntegerFields(t *testing.T) {
	// Given
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{
		"count": {Type: "integer"}, "ratio": {Type: "number"},
	}}
	for input, want := range map[string]string{
		`{"count":3,"ratio":1.5}`:     `{"count":3,"ratio":1.5}`,
		`{"count":3.0,"ratio":1}`:     `{"count":3.0,"ratio":1}`,
		`{"count":15e-1,"ratio":2}`:   `{"count":null,"ratio":2}`,
		`{"count":1.5,"ratio":2}`:     `{"count":null,"ratio":2}`,
		`{"count":-1.50e1,"ratio":0}`: `{"count":-1.50e1,"ratio":0}`,
	} {
		t.Run(input, func(t *testing.T) {
			// When
			out := filteredFixture(t, input, schema)
			// Then: a fractional value is no integer, as with any other type.
			require.JSONEq(t, want, string(out.Body))
		})
	}
}

func TestFilterRedactionWinsForAmbiguousUnion(t *testing.T) {
	// Given
	schema := &apiindex.Schema{AnyOf: []*apiindex.Schema{
		{Type: "object", Open: true},
		{Type: "object", Required: []string{"kind"}, Properties: map[string]*apiindex.Schema{"value": {Type: "string", Redact: true}}},
	}}
	// When
	out := filteredFixture(t, `{"value":"hidden"}`, schema)
	// Then
	require.JSONEq(t, `{"value":"[redacted]"}`, string(out.Body))
}

func TestFilterMergesAllOfDeclarations(t *testing.T) {
	// Given
	schema := &apiindex.Schema{AllOf: []*apiindex.Schema{
		{Type: "object", Properties: map[string]*apiindex.Schema{"name": {Type: "string"}}},
		{Type: "object", Properties: map[string]*apiindex.Schema{"value": {Type: "string", Redact: true}}},
	}}
	// When
	out := filteredFixture(t, `{"name":"safe","value":"hidden","extra":"hidden"}`, schema)
	// Then
	require.JSONEq(t, `{"name":"safe","value":"[redacted]"}`, string(out.Body))
	require.Equal(t, 1, out.OmittedProperties)
}

func TestFilterTypedOpenMapFiltersUnknownNestedProperties(t *testing.T) {
	// Given
	schema := &apiindex.Schema{Type: "object", AdditionalProperties: &apiindex.Schema{
		Type: "object", Properties: map[string]*apiindex.Schema{"name": {Type: "string"}},
	}}
	// When
	out := filteredFixture(t, `{"safe":{"name":"ok","unknown":"hidden"},"password":{"name":"hidden"}}`, schema)
	// Then
	require.JSONEq(t, `{"safe":{"name":"ok"},"password":"[redacted]"}`, string(out.Body))
	require.Equal(t, 1, out.OmittedProperties)
}

func TestFilterUsesSemanticEnumEqualityForCredentialAlternatives(t *testing.T) {
	for _, discriminator := range []struct{ raw, enum string }{
		{`"private"`, `"priv\u0061te"`},
		{`1.0`, `1`},
		{`1e999999999`, `1`},
	} {
		t.Run(discriminator.raw, func(t *testing.T) {
			// Given
			schema := &apiindex.Schema{AnyOf: []*apiindex.Schema{
				{Type: "object", Open: true},
				{Type: "object", Properties: map[string]*apiindex.Schema{
					"kind":  {Enum: []json.RawMessage{json.RawMessage(discriminator.enum)}},
					"value": {Type: "string", Redact: true},
				}},
			}}
			// When
			out := filteredFixture(t, `{"kind":`+discriminator.raw+`,"value":"hidden"}`, schema)
			// Then
			require.NotContains(t, string(out.Body), "hidden")
			var body struct {
				Value string `json:"value"`
			}
			require.NoError(t, json.Unmarshal(out.Body, &body))
			require.Equal(t, "[redacted]", body.Value)
		})
	}
}

func TestFilterJSONContractCannotBeBypassedWithTextMediaType(t *testing.T) {
	// Given
	resp := &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/plain"}},
		Body: io.NopCloser(strings.NewReader(`{"value":"hidden","extra":"hidden"}`))}
	t.Cleanup(func() { require.NoError(t, resp.Body.Close()) })
	schema := &apiindex.Schema{Type: "object", Properties: map[string]*apiindex.Schema{"value": {Redact: true}}}
	// When
	out, err := readResponse(resp, apiindex.Operation{Responses: map[string]*apiindex.Schema{"200": schema}})
	// Then
	require.NoError(t, err)
	require.JSONEq(t, `{"value":"[redacted]"}`, string(out.Body))
	require.Empty(t, out.BodyText)
	require.Equal(t, 1, out.OmittedProperties)
}

func TestFilterRedactsDeclaredFieldsEvenWhenOtherRequiredFieldsAreAbsent(t *testing.T) {
	// Given
	schema := &apiindex.Schema{Type: "object", Required: []string{"name", "access_token"},
		Properties: map[string]*apiindex.Schema{"name": {Type: "string"}, "access_token": {Type: "string", Redact: true}}}
	// When
	out := filteredFixture(t, `{"access_token":"hidden"}`, schema)
	// Then
	require.JSONEq(t, `{"access_token":"[redacted]"}`, string(out.Body))
}
