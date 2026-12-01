// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/google/jsonschema-go/jsonschema"
)

func (c *contract) response(r *http.Request, reply response) error {
	rule, exists := c.responses[contractMethod(r)+" "+contractPath(r)][reply.status]
	if !exists {
		if reply.status < 400 {
			return fmt.Errorf("%w: undocumented response status", ErrInvalidRequest)
		}
		rule = responseContract{media: map[string]*jsonschema.Resolved{"application/json": c.envelope}}
	}
	if len(rule.media) == 0 && reply.media == "" && len(reply.body) == 0 {
		return nil
	}
	schema, supported := rule.media[reply.media]
	if !supported {
		return fmt.Errorf("%w: unexpected response media type %q", ErrInvalidRequest, reply.media)
	}
	if schema != nil {
		return validateJSON(reply.body, schema)
	}
	return nil
}

func validateJSON(data []byte, schema *jsonschema.Resolved) error {
	// JSON Schema accepts decoded JSON values; they do not leave this boundary.
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("decode JSON: %w", err)
	}
	if err := schema.Validate(value); err != nil {
		return fmt.Errorf("validate JSON: %w", err)
	}
	return nil
}
