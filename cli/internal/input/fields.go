// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package input

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/daytona/clients/cli/internal/cerr"
)

// Fields is the shape of the JSON a request type accepts: an object's exact
// field names, a map's values (its keys are the caller's own), a list's
// items. A nil *Fields accepts any value.
type Fields struct {
	Object map[string]*Fields
	Map    *Fields
	List   *Fields
	// IsMap and IsList tell a map or list of free values from a leaf.
	IsMap, IsList bool
	// Union is a oneOf: an object whose discriminator picks its fields.
	Union *Union
	// Choice is an untagged oneOf of scalars and at most one object.
	Choice *Choice
}

// Choice is an untagged oneOf of scalars and at most one object or one array
// of scalars, such as a sandbox secret (a name, or {name, env}) or a GPU type
// selector (a name, or several). The generated Go type keeps such a value as
// raw JSON, so nothing but this check judges it. A value must be a scalar of
// one of the Scalars JSON kinds; when Object is set, an object whose keys are
// exactly Object's, with every Required key present and each key's value of
// one of its Kinds; when Items is set, an array whose items are scalars of one
// of the Items JSON kinds. null is refused unless a kind allows it. A string
// the value must carry (a scalar member, a required key, an item) must not be
// blank (empty or whitespace-only): these strings name things, and the
// platform takes no blank name.
type Choice struct {
	Scalars  []string
	Object   map[string]*Fields
	Required []string
	Kinds    map[string][]string
	Items    []string
}

// Union is a oneOf object: the value of its Key field names the member,
// whose fields are then exact like any object's.
type Union struct {
	Key     string
	Members map[string]*Fields
}

// CheckKeys refuses a key that is not exactly the name of a request field,
// at any depth (keys of map values are the caller's own and are not
// checked). The API matches field names exactly; a key that differs only in
// case would otherwise be read as the field by the CLI and refused by
// nothing.
func CheckKeys(f *Fields, v any) error {
	var path []string
	return checkKeys(f, v, &path)
}

func checkKeys(f *Fields, v any, path *[]string) error {
	if f == nil {
		return nil
	}
	switch {
	case f.Object != nil:
		object, ok := asObject(v)
		if !ok {
			return nil // a type mismatch; decoding reports it
		}
		for _, key := range sortedKeys(object) {
			child, known := f.Object[key]
			if !known {
				return unknownKey(f, key, *path)
			}
			*path = append(*path, key)
			err := checkKeys(child, object[key], path)
			*path = (*path)[:len(*path)-1]
			if err != nil {
				return err
			}
		}
	case f.Union != nil:
		return checkUnion(f.Union, v, path)
	case f.Choice != nil:
		return checkChoice(f.Choice, v, path)
	case f.IsMap:
		object, ok := asObject(v)
		if !ok {
			return nil
		}
		for _, key := range sortedKeys(object) {
			*path = append(*path, key)
			err := checkKeys(f.Map, object[key], path)
			*path = (*path)[:len(*path)-1]
			if err != nil {
				return err
			}
		}
	case f.IsList:
		items, ok := v.([]any)
		if values, isStrings := v.([]string); isStrings {
			// A repeatable flag's values (Body.Set from a []string flag).
			items, ok = make([]any, len(values)), true
			for i, value := range values {
				items[i] = value
			}
		}
		if !ok {
			return nil
		}
		for i, item := range items {
			*path = append(*path, fmt.Sprint(i))
			err := checkKeys(f.List, item, path)
			*path = (*path)[:len(*path)-1]
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// checkUnion checks a oneOf object: its discriminator must name a member,
// whose fields are then exact.
func checkUnion(u *Union, v any, path *[]string) error {
	where := ""
	if len(*path) > 0 {
		where = fmt.Sprintf(" (in %q)", strings.Join(*path, "."))
	}
	values := make([]string, 0, len(u.Members))
	for value := range u.Members {
		values = append(values, value)
	}
	sort.Strings(values)
	if v == nil {
		return nil // null: the caller decides whether the field is required
	}
	object, ok := asObject(v)
	if !ok {
		return cerr.Usage("invalid request body: want an object with %q one of %s%s", u.Key, strings.Join(values, ", "), where)
	}
	raw, ok := object[u.Key]
	if !ok {
		for _, key := range sortedKeys(object) {
			if strings.EqualFold(key, u.Key) {
				return unknownKey(&Fields{Object: map[string]*Fields{u.Key: nil}}, key, *path)
			}
		}
		return cerr.Usage("invalid request body: %q is required%s", u.Key, where).WithHint("one of %s", strings.Join(values, ", "))
	}
	value, _ := raw.(string)
	member, ok := u.Members[value]
	if !ok {
		return cerr.Usage("invalid request body: unknown %s %v%s", u.Key, raw, where).WithHint("one of %s", strings.Join(values, ", "))
	}
	return checkKeys(member, v, path)
}

// checkChoice checks a value of an untagged oneOf of scalars and at most one
// object (Choice).
func checkChoice(c *Choice, v any, path *[]string) error {
	at := strings.Join(*path, ".")
	if items, isList := asItems(v); isList && c.Items != nil {
		for i, item := range items {
			itemAt := fmt.Sprintf("%s.%d", at, i)
			kind := schemaKindOf(item)
			if !slices.Contains(c.Items, kind) && !(kind == "integer" && slices.Contains(c.Items, "number")) {
				return cerr.Usage("invalid request body: %q must be %s, not %s", itemAt, kindsText(c.Items, false), kindArticle(kind))
			}
			if s, ok := item.(string); ok && strings.TrimSpace(s) == "" {
				return cerr.Usage("invalid request body: %q must not be blank", itemAt)
			}
		}
		return nil
	}
	kind := schemaKindOf(v)
	object, isObject := asObject(v)
	if !isObject || c.Object == nil {
		if !slices.Contains(c.Scalars, kind) && !(kind == "integer" && slices.Contains(c.Scalars, "number")) {
			return cerr.Usage("invalid request body: %q must be %s, not %s", at, choiceText(c), kindArticle(kind))
		}
		if s, ok := v.(string); ok && strings.TrimSpace(s) == "" {
			return cerr.Usage("invalid request body: %q must not be blank", at)
		}
		return nil
	}
	for _, key := range sortedKeys(object) {
		if _, known := c.Object[key]; !known {
			return unknownKey(&Fields{Object: c.Object}, key, *path)
		}
	}
	where := fmt.Sprintf(" (in %q)", at)
	for _, key := range c.Required {
		value, present := object[key]
		if !present {
			return cerr.Usage("invalid request body: field %q is required%s", key, where)
		}
		if s, ok := value.(string); ok && strings.TrimSpace(s) == "" {
			return cerr.Usage("invalid request body: field %q%s must not be blank", key, where)
		}
	}
	for _, key := range sortedKeys(object) {
		kinds := c.Kinds[key]
		got := schemaKindOf(object[key])
		if len(kinds) > 0 && !slices.Contains(kinds, got) && !(got == "integer" && slices.Contains(kinds, "number")) {
			return cerr.Usage("invalid request body: field %q%s must be %s, not %s", key, where, kindsText(kinds, false), kindArticle(got))
		}
		*path = append(*path, key)
		err := checkKeys(c.Object[key], object[key], path)
		*path = (*path)[:len(*path)-1]
		if err != nil {
			return err
		}
	}
	return nil
}

// jsonKind names the JSON type of a decoded value: null, string, integer,
// number, boolean, object or array.
func schemaKindOf(v any) string {
	switch n := v.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64:
		if n == math.Trunc(n) && !math.IsInf(n, 0) {
			return "integer"
		}
		return "number"
	case json.Number:
		if _, err := n.Int64(); err == nil {
			return "integer"
		}
		return "number"
	case int, int32, int64, uint, uint32, uint64:
		return "integer"
	case float32:
		return "number"
	case []any:
		return "array"
	}
	if _, ok := asObject(v); ok {
		return "object"
	}
	return "unknown"
}

func kindArticle(kind string) string {
	switch kind {
	case "null":
		return "null"
	case "integer", "object", "array":
		return "an " + kind
	}
	return "a " + kind
}

func kindsText(kinds []string, object bool) string {
	parts := make([]string, 0, len(kinds)+1)
	for _, kind := range kinds {
		if kind == "null" {
			parts = append(parts, "null")
		} else {
			parts = append(parts, kindArticle(kind))
		}
	}
	if object {
		parts = append(parts, "an object")
	}
	return strings.Join(parts, " or ")
}

func unknownKey(f *Fields, key string, path []string) error {
	where := ""
	if len(path) > 0 {
		where = fmt.Sprintf(" (in %q)", strings.Join(path, "."))
	}
	e := cerr.Usage("invalid request body: unknown field %q%s", key, where)
	for name := range f.Object {
		if strings.EqualFold(name, key) {
			return e.WithHint("field names are exact: did you mean %q?", name)
		}
	}
	return e
}

// choiceText names what a Choice accepts: "a string or an object", "a string
// or an array of strings".
func choiceText(c *Choice) string {
	text := kindsText(c.Scalars, c.Object != nil)
	if c.Items != nil {
		plural := make([]string, len(c.Items))
		for i, kind := range c.Items {
			plural[i] = kind + "s"
		}
		text += " or an array of " + strings.Join(plural, " or ")
	}
	return text
}

// asItems reads a JSON array, or a repeatable flag's values (Body.Set from a
// []string flag).
func asItems(v any) ([]any, bool) {
	switch node := v.(type) {
	case []any:
		return node, true
	case []string:
		items := make([]any, len(node))
		for i, value := range node {
			items[i] = value
		}
		return items, true
	}
	return nil, false
}

func asObject(v any) (map[string]any, bool) {
	switch node := v.(type) {
	case Body:
		return node, true
	case map[string]any:
		return node, true
	}
	return nil, false
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
