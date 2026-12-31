// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package input

import (
	"encoding"
	"encoding/json"
	"flag"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	gen "github.com/daytona/clients/cli/gen/api"
)

var updateFields = flag.Bool("update", false, "rewrite request_fields_gen.go")

// decodedRequests are the request types --file bodies decode into
// (input.Decode / workload.DecodeBody); a missing one fails Decode at run
// time and every --file command's tests with it.
var decodedRequests = []any{
	gen.CreateGpuSandboxRequest{},
	gen.CreateImageRequest{},
	gen.CreateMacosSandboxRequest{},
	gen.CreateReservationRequest{},
	gen.CreateReservationsBulkRequest{},
	gen.CreateSandboxFromSnapshotRequest{},
	gen.CreateSandboxImageRequest{},
	gen.CreateSandboxRequest{},
	gen.CreateSandboxSnapshotRequest{},
	gen.CreateVolumeRequest{},
	gen.CreateWindowsSandboxRequest{},
	gen.SetSandboxLabelsRequest{},
	gen.UpdateSandboxLifecyclePolicyRequest{},
}

var (
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// fieldsFailure reports a type the table cannot describe; tests set it to
// t.Fatalf so a new raw-JSON type never becomes an unchecked leaf.
var fieldsFailure = func(format string, a ...any) { panic(fmt.Sprintf(format, a...)) }

// fieldsOf builds the JSON shape encoding/json accepts for t.
func fieldsOf(t reflect.Type, depth int) *Fields {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if depth > 20 {
		return nil
	}
	if reflect.PointerTo(t).Implements(jsonUnmarshaler) || reflect.PointerTo(t).Implements(textUnmarshaler) {
		if t.PkgPath() != reflect.TypeFor[gen.CreateImageRequest]().PkgPath() {
			return nil // a scalar such as a time, a date or a UUID
		}
		if member, ok := singleMember(t); ok {
			return fieldsOf(member, depth+1)
		}
		if isUnion(t) {
			return unionFields(t, depth)
		}
		fieldsFailure("%s decodes its own JSON and is not a union the table can expand: teach fieldsOf its shape", t)
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		f := &Fields{Object: map[string]*Fields{}}
		collectFields(t, f.Object, depth)
		return f
	case reflect.Map:
		return &Fields{IsMap: true, Map: fieldsOf(t.Elem(), depth+1)}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return nil
		}
		return &Fields{IsList: true, List: fieldsOf(t.Elem(), depth+1)}
	}
	return nil
}

// isUnion reports a generated oneOf type: a struct holding only the raw
// `union` JSON.
func isUnion(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.NumField() == 1 && t.Field(0).Name == "union" &&
		t.Field(0).Type == reflect.TypeFor[json.RawMessage]()
}

// singleMember reports the one member type of a generated oneOf that wraps a
// single $ref (the contract's way to attach a default or a description to a
// referenced schema): it decodes exactly as that member does.
func singleMember(t reflect.Type) (reflect.Type, bool) {
	if !isUnion(t) {
		return nil, false
	}
	var member reflect.Type
	for i := range t.NumMethod() {
		m := t.Method(i)
		if !strings.HasPrefix(m.Name, "As") || m.Type.NumOut() != 2 {
			continue
		}
		if member != nil {
			return nil, false
		}
		member = m.Type.Out(0)
	}
	return member, member != nil
}

// unionFields describes a generated oneOf type: each member (the As<Name>N
// methods) by its own fields, selected by the member's discriminator value,
// which the contract's schema of the same name declares. An untagged union of
// scalars and a single object (a name, or an object that spells it out) is a
// Choice (scalarOrObjectFields).
func unionFields(t reflect.Type, depth int) *Fields {
	schema := contractSchema(t.Name())
	oneOf, _ := schema["oneOf"].([]any)
	if len(oneOf) == 0 {
		fieldsFailure("%s: no oneOf schema %q in the contract", t, t.Name())
		return nil
	}
	if f, ok := scalarOrObjectFields(t, oneOf, depth); ok {
		return f
	}
	u := &Union{Members: map[string]*Fields{}}
	for i, raw := range oneOf {
		fields, ok := unionMember(t, i, raw, depth)
		if !ok {
			return nil
		}
		memberSchema := resolveSchema(raw)
		properties, _ := memberSchema["properties"].(map[string]any)
		key, value := "", ""
		names := make([]string, 0, len(properties))
		for name, prop := range properties {
			names = append(names, name)
			p, _ := prop.(map[string]any)
			if p["x-daytona-exact-enum"] == "discriminator" {
				enum, _ := p["enum"].([]any)
				if len(enum) != 1 {
					fieldsFailure("%s member %d: discriminator %q needs one value", t, i, name)
					return nil
				}
				key, value = name, fmt.Sprint(enum[0])
			}
		}
		if key == "" || (u.Key != "" && u.Key != key) {
			fieldsFailure("%s member %d: no single discriminator property", t, i)
			return nil
		}
		if !sameFields(t, i, fields, names) {
			return nil
		}
		u.Key = key
		u.Members[value] = fields
	}
	return &Fields{Union: u}
}

// unionMember is the fields of member i of a generated oneOf type, read from
// its accessor: As<Name>i, or As<Schema> for a member that is a $ref.
func unionMember(t reflect.Type, i int, raw any, depth int) (*Fields, bool) {
	accessor := fmt.Sprintf("As%s%d", t.Name(), i)
	if m, _ := raw.(map[string]any); m != nil {
		if ref, ok := m["$ref"].(string); ok {
			accessor = "As" + strings.TrimPrefix(ref, "#/components/schemas/")
		}
	}
	member, ok := t.MethodByName(accessor)
	if !ok || member.Type.NumOut() != 2 {
		fieldsFailure("%s: no %s member accessor", t, accessor)
		return nil, false
	}
	return fieldsOf(member.Type.Out(0), depth+1), true
}

// scalarOrObjectFields describes an untagged oneOf whose members are scalars
// and at most one object (a name, or an object that spells it out) or one
// array of scalars (a name, or several) as a Choice: the scalar members' JSON
// types, the object's exact keys, its required keys and each key's JSON
// types, and the array items' JSON types, all read from the contract. The
// generated Go type keeps such a value as raw JSON, so CheckKeys is what
// judges it. ok is false for any other oneOf.
func scalarOrObjectFields(t reflect.Type, oneOf []any, depth int) (*Fields, bool) {
	c := &Choice{}
	for i, raw := range oneOf {
		memberSchema := sameKindAnyOf(resolveSchema(raw))
		switch kind, _ := memberSchema["type"].(string); kind {
		case "string", "integer", "number", "boolean":
			c.Scalars = append(c.Scalars, kind)
		case "object":
			if c.Object != nil {
				return nil, false
			}
			properties, _ := memberSchema["properties"].(map[string]any)
			names := make([]string, 0, len(properties))
			kinds := map[string][]string{}
			for name, prop := range properties {
				p, _ := prop.(map[string]any)
				if p["x-daytona-exact-enum"] == "discriminator" {
					return nil, false
				}
				names = append(names, name)
				kinds[name] = schemaKinds(p)
			}
			fields, ok := unionMember(t, i, raw, depth)
			if !ok || !sameFields(t, i, fields, names) {
				return nil, true
			}
			c.Object = fields.Object
			c.Kinds = kinds
			required, _ := memberSchema["required"].([]any)
			for _, name := range required {
				c.Required = append(c.Required, fmt.Sprint(name))
			}
			sort.Strings(c.Required)
		case "array":
			items := resolveSchema(memberSchema["items"])
			kinds := schemaKinds(items)
			if c.Items != nil || len(kinds) == 0 {
				return nil, false
			}
			for _, kind := range kinds {
				switch kind {
				case "string", "integer", "number", "boolean":
				default:
					return nil, false
				}
			}
			c.Items = kinds
		default:
			return nil, false
		}
	}
	if len(c.Scalars) == 0 || (c.Object == nil) == (c.Items == nil) {
		return nil, false
	}
	sort.Strings(c.Scalars)
	return &Fields{Choice: c}, true
}

// sameKindAnyOf returns the first anyOf member of schema when every member has
// the same JSON type (and, for arrays, the same item type), such as an open
// enum or any other string: every member then decodes the same JSON. It
// returns schema unchanged otherwise (a schema with its own type, no anyOf,
// object members, or members of different types).
func sameKindAnyOf(schema map[string]any) map[string]any {
	anyOf, _ := schema["anyOf"].([]any)
	if _, typed := schema["type"]; typed || len(anyOf) == 0 {
		return schema
	}
	first := resolveSchema(anyOf[0])
	kinds := strings.Join(schemaKinds(first), ",")
	items := strings.Join(schemaKinds(resolveSchema(first["items"])), ",")
	if kinds == "" || kinds == "object" {
		return schema
	}
	for _, raw := range anyOf[1:] {
		member := resolveSchema(raw)
		if strings.Join(schemaKinds(member), ",") != kinds || strings.Join(schemaKinds(resolveSchema(member["items"])), ",") != items {
			return schema
		}
	}
	return first
}

// schemaKinds is a property schema's JSON types (`type` as a string or a
// list); nil when the schema names none.
func schemaKinds(schema map[string]any) []string {
	var kinds []string
	switch typ := schema["type"].(type) {
	case string:
		kinds = []string{typ}
	case []any:
		for _, kind := range typ {
			kinds = append(kinds, fmt.Sprint(kind))
		}
	}
	sort.Strings(kinds)
	return kinds
}

// sameFields reports whether a member's Go fields are the contract's
// properties, failing the table when they are not.
func sameFields(t reflect.Type, i int, fields *Fields, names []string) bool {
	got := []string{}
	if fields != nil {
		for name := range fields.Object {
			got = append(got, name)
		}
	}
	sort.Strings(names)
	sort.Strings(got)
	if strings.Join(names, ",") != strings.Join(got, ",") {
		fieldsFailure("%s member %d: Go fields %v, contract properties %v", t, i, got, names)
		return false
	}
	return true
}

var contractSchemas map[string]any

func contractSchema(name string) map[string]any {
	if contractSchemas == nil {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contract", "api-openapi.json"))
		if err != nil {
			fieldsFailure("read the contract: %v", err)
			return nil
		}
		var doc struct {
			Components struct {
				Schemas map[string]any `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			fieldsFailure("parse the contract: %v", err)
			return nil
		}
		contractSchemas = doc.Components.Schemas
	}
	schema, _ := contractSchemas[name].(map[string]any)
	return schema
}

func resolveSchema(raw any) map[string]any {
	schema, _ := raw.(map[string]any)
	if ref, ok := schema["$ref"].(string); ok {
		return contractSchema(strings.TrimPrefix(ref, "#/components/schemas/"))
	}
	return schema
}

func collectFields(t reflect.Type, out map[string]*Fields, depth int) {
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, _, _ := strings.Cut(tag, ",")
		if f.Anonymous && name == "" {
			ft := f.Type
			if ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() == reflect.Struct {
				collectFields(ft, out, depth)
				continue
			}
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		out[name] = fieldsOf(f.Type, depth+1)
	}
}

// fieldsLiteral renders f as Go source.
func fieldsLiteral(f *Fields) string {
	switch {
	case f == nil:
		return "nil"
	case f.Object != nil:
		names := make([]string, 0, len(f.Object))
		for name := range f.Object {
			names = append(names, name)
		}
		sort.Strings(names)
		var b strings.Builder
		b.WriteString("&Fields{Object: map[string]*Fields{\n")
		for _, name := range names {
			fmt.Fprintf(&b, "%q: %s,\n", name, fieldsLiteral(f.Object[name]))
		}
		b.WriteString("}}")
		return b.String()
	case f.IsMap:
		return "&Fields{IsMap: true, Map: " + fieldsLiteral(f.Map) + "}"
	case f.IsList:
		return "&Fields{IsList: true, List: " + fieldsLiteral(f.List) + "}"
	case f.Choice != nil:
		names := make([]string, 0, len(f.Choice.Object))
		for name := range f.Choice.Object {
			names = append(names, name)
		}
		sort.Strings(names)
		var b strings.Builder
		if f.Choice.Object == nil {
			fmt.Fprintf(&b, "&Fields{Choice: &Choice{Scalars: %#v, Items: %#v}}", f.Choice.Scalars, f.Choice.Items)
			return b.String()
		}
		fmt.Fprintf(&b, "&Fields{Choice: &Choice{Scalars: %#v, Object: map[string]*Fields{\n", f.Choice.Scalars)
		for _, name := range names {
			fmt.Fprintf(&b, "%q: %s,\n", name, fieldsLiteral(f.Choice.Object[name]))
		}
		fmt.Fprintf(&b, "}, Required: %#v, Kinds: map[string][]string{\n", f.Choice.Required)
		for _, name := range names {
			fmt.Fprintf(&b, "%q: %#v,\n", name, f.Choice.Kinds[name])
		}
		b.WriteString("}}}")
		return b.String()
	case f.Union != nil:
		values := make([]string, 0, len(f.Union.Members))
		for value := range f.Union.Members {
			values = append(values, value)
		}
		sort.Strings(values)
		var b strings.Builder
		fmt.Fprintf(&b, "&Fields{Union: &Union{Key: %q, Members: map[string]*Fields{\n", f.Union.Key)
		for _, value := range values {
			fmt.Fprintf(&b, "%q: %s,\n", value, fieldsLiteral(f.Union.Members[value]))
		}
		b.WriteString("}}}")
		return b.String()
	}
	return "nil"
}

// registerFields adds a test type's table, as the generated file does for
// the request types.
func registerFields[T any](t *testing.T) {
	t.Helper()
	var v T
	key := fmt.Sprintf("%T", v)
	requestFields[key] = fieldsOf(reflect.TypeFor[T](), 0)
	t.Cleanup(func() { delete(requestFields, key) })
}

func renderRequestFields(t *testing.T) []byte {
	t.Helper()
	failFieldsWith(t)
	var b strings.Builder
	b.WriteString("// Copyright Daytona Platforms Inc.\n// SPDX-License-Identifier: AGPL-3.0\n\n")
	b.WriteString("// Code generated by `go test ./internal/input -run TestRequestFieldsAreCurrent -update`. DO NOT EDIT.\n\n")
	b.WriteString("package input\n\n")
	b.WriteString("// requestFields holds the exact JSON field names of every request type a\n// --file body decodes into, keyed by the type's %T name.\n")
	b.WriteString("var requestFields = map[string]*Fields{\n")
	for _, v := range decodedRequests {
		fmt.Fprintf(&b, "%q: %s,\n", fmt.Sprintf("%T", v), fieldsLiteral(fieldsOf(reflect.TypeOf(v), 0)))
	}
	b.WriteString("}\n")
	src, err := format.Source([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// The committed table must match the generated request types.
func TestRequestFieldsAreCurrent(t *testing.T) {
	want := renderRequestFields(t)
	if *updateFields {
		if err := os.WriteFile("request_fields_gen.go", want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile("request_fields_gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatal("request_fields_gen.go is stale: run go test ./internal/input -run TestRequestFieldsAreCurrent -update")
	}
}

// Every union of the generated API types expands to its members, so a new
// oneOf in a request becomes checked, not an unchecked leaf.
func TestEveryGeneratedUnionExpands(t *testing.T) {
	failFieldsWith(t)
	for _, v := range []any{gen.PublicImageSource{}, gen.ImageSourceValue{}} {
		f := fieldsOf(reflect.TypeOf(v), 0)
		if f == nil || f.Union == nil || len(f.Union.Members) < 2 {
			t.Fatalf("%T: %+v", v, f)
		}
	}
}

// failFieldsWith makes fieldsOf fail t for the rest of the test.
func failFieldsWith(t *testing.T) {
	t.Helper()
	previous := fieldsFailure
	fieldsFailure = t.Fatalf
	t.Cleanup(func() { fieldsFailure = previous })
}

// A secret attachment is a name or an object that names its variable: names
// pass as they are, an object's keys are exact.
func TestDecode_secretAttachmentsTakeNamesAndObjects(t *testing.T) {
	b := Body{"image": "base", "secrets": []any{"API_KEY", map[string]any{"name": "tenant-key", "env": "OPENAI_API_KEY"}}}
	req, err := Decode[gen.CreateSandboxRequest](b)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(req.Secrets)
	if err != nil || string(raw) != `["API_KEY",{"env":"OPENAI_API_KEY","name":"tenant-key"}]` {
		t.Fatalf("secrets %s, %v", raw, err)
	}
	b = Body{"image": "base", "secrets": []any{map[string]any{"name": "tenant-key", "Env": "X"}}}
	if _, err := Decode[gen.CreateSandboxRequest](b); err == nil || !strings.Contains(err.Error(), `unknown field "Env" (in "secrets.0")`) {
		t.Fatalf("Decode: %v", err)
	}
}

// A secret attachment is checked locally: the generated type keeps it as raw
// JSON, so nothing else would refuse a wrong item before the API does.
func TestDecode_secretAttachmentsRefuseWrongItems(t *testing.T) {
	cases := []struct {
		name string
		item any
		want string
	}{
		{"number", json.Number("1"), `"secrets.0" must be a string or an object, not an integer`},
		{"float", 1.5, `"secrets.0" must be a string or an object, not a number`},
		{"boolean", true, `"secrets.0" must be a string or an object, not a boolean`},
		{"array", []any{"a"}, `"secrets.0" must be a string or an object, not an array`},
		{"null", nil, `"secrets.0" must be a string or an object, not null`},
		{"empty name", "", `"secrets.0" must not be blank`},
		{"whitespace name", " \t", `"secrets.0" must not be blank`},
		{"empty object", map[string]any{}, `field "name" is required (in "secrets.0")`},
		{"env only", map[string]any{"env": "X"}, `field "name" is required (in "secrets.0")`},
		{"numeric name", map[string]any{"name": json.Number("1")}, `field "name" (in "secrets.0") must be a string, not an integer`},
		{"empty object name", map[string]any{"name": ""}, `field "name" (in "secrets.0") must not be blank`},
		{"whitespace object name", map[string]any{"name": "  ", "env": "X"}, `field "name" (in "secrets.0") must not be blank`},
		{"numeric env", map[string]any{"name": "a", "env": json.Number("5")}, `field "env" (in "secrets.0") must be null or a string, not an integer`},
		{"unknown key", map[string]any{"name": "a", "extra": "x"}, `unknown field "extra" (in "secrets.0")`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sandbox := Body{"image": "base", "secrets": []any{"OK", tc.item}}
			_, err := Decode[gen.CreateSandboxRequest](sandbox)
			want := strings.Replace(tc.want, "secrets.0", "secrets.1", 1)
			if err == nil || !strings.Contains(err.Error(), "invalid request body: "+want) {
				t.Fatalf("CreateSandboxRequest: %v, want %q", err, want)
			}
			macos := Body{"image": "macos-15", "secrets": []any{tc.item}}
			if _, err := Decode[gen.CreateMacosSandboxRequest](macos); err == nil || !strings.Contains(err.Error(), "invalid request body: "+tc.want) {
				t.Fatalf("CreateMacosSandboxRequest: %v, want %q", err, tc.want)
			}
		})
	}
}

// Valid items decode and are sent as given: names, {name}, {name, env} and
// an explicit null env.
func TestDecode_secretAttachmentsKeepValidItems(t *testing.T) {
	items := []any{"API_KEY", map[string]any{"name": "a"}, map[string]any{"name": "b", "env": "B"}, map[string]any{"name": "c", "env": nil}}
	for _, decode := range []func(Body) (json.RawMessage, error){
		func(b Body) (json.RawMessage, error) {
			req, err := Decode[gen.CreateSandboxRequest](b)
			if err != nil {
				return nil, err
			}
			return json.Marshal(req.Secrets)
		},
		func(b Body) (json.RawMessage, error) {
			req, err := Decode[gen.CreateMacosSandboxRequest](b)
			if err != nil {
				return nil, err
			}
			return json.Marshal(req.Secrets)
		},
	} {
		raw, err := decode(Body{"image": "base", "secrets": items})
		if err != nil || string(raw) != `["API_KEY",{"name":"a"},{"env":"B","name":"b"},{"env":null,"name":"c"}]` {
			t.Fatalf("secrets %s, %v", raw, err)
		}
	}
}

// A repeatable flag sets a []string, which is checked like a decoded list.
func TestDecode_secretAttachmentsFromAFlagAreChecked(t *testing.T) {
	if _, err := Decode[gen.CreateSandboxRequest](Body{"secrets": []string{"A", ""}}); err == nil || !strings.Contains(err.Error(), `"secrets.1" must not be blank`) {
		t.Fatalf("Decode: %v", err)
	}
	req, err := Decode[gen.CreateSandboxRequest](Body{"secrets": []string{"A", "B"}})
	if err != nil {
		t.Fatal(err)
	}
	if raw, err := json.Marshal(req.Secrets); err != nil || string(raw) != `["A","B"]` {
		t.Fatalf("secrets %s, %v", raw, err)
	}
}

// A GPU type selector is one type name or several in order of preference:
// names and arrays of names decode and are sent as given; any other shape,
// and a blank name, is refused before any request.
func TestDecode_gpuTypeSelector(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  string
	}{
		{"h100", `"h100"`},
		{[]any{"h100", "a100"}, `["h100","a100"]`},
		{[]string{"h100", "a100"}, `["h100","a100"]`},
		{[]any{}, `[]`},
	} {
		req, err := Decode[gen.CreateGpuSandboxRequest](Body{"image": "cuda", "gpu": 1, "gpu_type": tc.value})
		if err != nil {
			t.Fatalf("%v: %v", tc.value, err)
		}
		raw, err := json.Marshal(req.GpuType)
		if err != nil || string(raw) != tc.want {
			t.Fatalf("%v: %s, %v", tc.value, raw, err)
		}
	}
	for _, tc := range []struct {
		name  string
		value any
		want  string
	}{
		{"number", json.Number("1"), `"gpu_type" must be a string or an array of strings, not an integer`},
		{"boolean", true, `"gpu_type" must be a string or an array of strings, not a boolean`},
		{"object", map[string]any{"name": "h100"}, `"gpu_type" must be a string or an array of strings, not an object`},
		{"blank", " ", `"gpu_type" must not be blank`},
		{"numeric item", []any{"h100", json.Number("2")}, `"gpu_type.1" must be a string, not an integer`},
		{"nested item", []any{[]any{"h100"}}, `"gpu_type.0" must be a string, not an array`},
		{"blank item", []any{"h100", ""}, `"gpu_type.1" must not be blank`},
		{"blank flag item", []string{"", "h100"}, `"gpu_type.0" must not be blank`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Decode[gen.CreateGpuSandboxRequest](Body{"image": "cuda", "gpu": 1, "gpu_type": tc.value})
			if err == nil || !strings.Contains(err.Error(), "invalid request body: "+tc.want) {
				t.Fatalf("%v, want %q", err, tc.want)
			}
		})
	}
}
