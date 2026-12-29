// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func fixtureIndex(t *testing.T) (generatedIndex, string) {
	t.Helper()
	review, err := readJSON[classification]("classification.json")
	require.NoError(t, err)
	review.Properties["Fixture.neutral"] = "keep"
	review.Properties["Fixture.neutral_password"] = "keep"
	review.Properties["Fixture.reviewed_url"] = "keep"
	review.Properties["Deep.a.b.c.d.deep_token"] = "redact"
	data, err := json.Marshal(review)
	require.NoError(t, err)
	root := t.TempDir()
	reviewPath := filepath.Join(root, "review.json")
	require.NoError(t, os.WriteFile(reviewPath, data, 0o600))
	out := filepath.Join(root, "index")
	require.NoError(t, generate("testdata/contract.json", reviewPath, out))
	index, err := readJSON[generatedIndex](filepath.Join(out, "index.json"))
	require.NoError(t, err)
	require.NoError(t, resolveResponses(index.Operations, index.Schemas))
	unclassified, err := os.ReadFile(filepath.Join(out, "unclassified.txt"))
	require.NoError(t, err)
	return index, string(unclassified)
}

func operation(t *testing.T, index generatedIndex, id string) Operation {
	t.Helper()
	for _, op := range index.Operations {
		if op.ID == id {
			return op
		}
	}
	t.Fatalf("operation %s missing", id)
	return Operation{}
}

func TestUnknownPropertiesAreRedactedAndReported(t *testing.T) {
	// Given / When
	index, report := fixtureIndex(t)
	// Then
	schema := operation(t, index, "get_fixture").Responses["200"]
	require.True(t, schema.Properties["unknown_api_token"].Redact)
	require.Contains(t, report, "property Fixture.unknown_api_token\n")
	require.NotContains(t, report, "property Fixture.safe\n")
	require.False(t, schema.Properties["reviewed_url"].Redact)
}

func TestSchemaMarkersOverrideReviewedKeep(t *testing.T) {
	// Given / When
	index, _ := fixtureIndex(t)
	// Then
	schema := operation(t, index, "get_fixture").Responses["200"]
	for _, name := range []string{"neutral", "neutral_password"} {
		require.True(t, schema.Properties[name].Redact, name)
	}
	require.True(t, schema.Properties["neutral"].WriteOnly)
}

func TestResponseSchemasRetainDeepFilteringMetadata(t *testing.T) {
	// Given / When
	index, _ := fixtureIndex(t)
	// Then
	schema := operation(t, index, "get_fixture").Responses["200"]
	for _, deep := range []*Schema{
		schema.Properties["nested"], schema.Properties["items"].Items,
		schema.Properties["choice"].AnyOf[1], schema.Properties["union"].OneOf[0],
		schema.Properties["intersection"].AllOf[0],
	} {
		leaf := deep.Properties["a"].Properties["b"].Properties["c"].Properties["d"]
		require.True(t, leaf.Properties["deep_token"].Redact)
		require.Equal(t, "string", leaf.Properties["visible"].Type)
		require.False(t, leaf.Open)
	}
}

func TestOpenObjectsAndCyclesAreExplicit(t *testing.T) {
	// Given / When
	index, _ := fixtureIndex(t)
	// Then
	props := operation(t, index, "get_fixture").Responses["200"].Properties
	require.True(t, props["labels"].Open)
	require.Equal(t, "string", props["labels"].AdditionalProperties.Type)
	require.True(t, props["options"].Open)
	require.True(t, props["explicit_open"].Open)
	require.False(t, props["closed"].Open)
	require.True(t, props["recursive"].Properties["next"].Redact)
	require.True(t, props["nullable"].Nullable)
	require.True(t, props["nullable_ref"].Nullable)
}

func TestUnknownWritesAndHeadersAreOmittedAndReported(t *testing.T) {
	// Given / When
	index, report := fixtureIndex(t)
	// Then
	for _, op := range index.Operations {
		require.NotContains(t, []string{"restore_new_sandbox", "get_unknown_header", "get_by_key", "list_sandboxes",
			"get_user_only", "get_public", "get_two_bearers"}, op.ID)
	}
	require.Contains(t, report, "operation restore_new_sandbox: unclassified write\n")
	require.Contains(t, report, "operation get_unknown_header: required header X-New-Required\n")
	require.Contains(t, report, "operation get_by_key: required header Idempotency-Key\n")
	require.Len(t, operation(t, index, "set_sandbox_network_policy").Parameters, 2)
	require.Contains(t, index.Refusals["list_sandboxes"], "sandbox_list")
}

func TestFutureGPUCreatesReceiveCreateClassification(t *testing.T) {
	// Given / When
	index, _ := fixtureIndex(t)
	// Then
	for _, id := range []string{"create_gpu_sandbox", "create_gpu_sandbox_from_snapshot"} {
		op := operation(t, index, id)
		require.Equal(t, "create", op.Policy)
		require.Equal(t, "write", op.Class)
		require.Equal(t, []string{"api_key", "platform_token"}, op.Security)
	}
}

func TestRequestSchemaStopsAtDepthFour(t *testing.T) {
	// Given / When
	index, _ := fixtureIndex(t)
	// Then
	root := operation(t, index, "create_gpu_sandbox").RequestBody
	leaf := root.Properties["level1"].Properties["level2"].Properties["level3"].Properties["level4"]
	require.Equal(t, "object", leaf.Type)
	require.Empty(t, leaf.Properties)
	// The unlisted object is not presented as one that takes no fields.
	require.True(t, leaf.Open)
}

func TestRequestAlternativesDoNotDeepenTheSchema(t *testing.T) {
	// Given: optional objects written as a null-or-object alternative.
	object := func(properties map[string]*wireSchema) *wireSchema {
		return &wireSchema{Type: json.RawMessage(`"object"`), Properties: properties}
	}
	optional := func(properties map[string]*wireSchema) *wireSchema {
		return &wireSchema{OneOf: []*wireSchema{{Type: json.RawMessage(`"null"`)}, object(properties)}}
	}
	raw := object(map[string]*wireSchema{"bucket": optional(map[string]*wireSchema{
		"credentials": optional(map[string]*wireSchema{"secret": {Type: json.RawMessage(`"string"`)}}),
	})})
	g := generator{unreviewed: map[string]bool{}}
	walker := g.walker(false)
	// When
	schema := walker.walk(raw, schemaPosition{name: "Request"})
	// Then: two levels of properties stay listed.
	credentials := schema.Properties["bucket"].OneOf[1].Properties["credentials"].OneOf[1]
	require.Equal(t, "string", credentials.Properties["secret"].Type)
}

func TestGenerationIsDeterministicAndCurrent(t *testing.T) {
	// Given
	out := t.TempDir()
	expected := "../../gen/mcp/apiindex"
	// When / Then: independent traversals must reproduce every committed byte.
	for range 3 {
		require.NoError(t, generate("../../../contract/api-openapi.json", "classification.json", out))
		entries, err := os.ReadDir(out)
		require.NoError(t, err)
		for _, entry := range entries {
			got, err := os.ReadFile(filepath.Join(out, entry.Name()))
			require.NoError(t, err)
			want, err := os.ReadFile(filepath.Join(expected, entry.Name()))
			require.NoError(t, err)
			require.Equal(t, string(want), string(got), entry.Name())
		}
	}
}

func TestDescriptionsAreTruncatedByCharacters(t *testing.T) {
	// Given
	text := strings.Repeat("界", 200)
	// When
	got := short(text)
	// Then
	require.Equal(t, strings.Repeat("界", 160), got)
}

func TestOnlyRequestDescriptionsAreTruncated(t *testing.T) {
	// Given
	raw := &wireSchema{Description: strings.Repeat("界", 200)}
	g := generator{unreviewed: map[string]bool{}}
	request, response := g.walker(false), g.walker(true)
	// When
	requestSchema := request.walk(raw, schemaPosition{name: "Request"})
	responseSchema := response.walk(raw, schemaPosition{name: "Response"})
	// Then
	require.Len(t, []rune(requestSchema.Description), 160)
	require.Equal(t, raw.Description, responseSchema.Description)
}

func TestGeneratedReviewGateFailsForUnclassifiedFixture(t *testing.T) {
	// Given: generation succeeds with the sensitive field already redacted.
	out := t.TempDir()
	require.NoError(t, generate("testdata/contract.json", "classification.json", out))
	require.NoError(t, os.WriteFile(filepath.Join(out, "go.mod"), []byte("module fixture\n\ngo 1.26.0\n"), 0o600))
	cmd := exec.CommandContext(t.Context(), "go", "test", "-run", "^TestClassificationsReviewed$", ".")
	cmd.Dir = out
	cmd.Env = append(os.Environ(), "GOWORK=off")
	// When
	output, err := cmd.CombinedOutput()
	// Then: the generated Go gate, rather than compilation, rejects the queue.
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Contains(t, string(output), "--- FAIL: TestClassificationsReviewed")
	require.Contains(t, string(output), "property Fixture.unknown_api_token")
}
