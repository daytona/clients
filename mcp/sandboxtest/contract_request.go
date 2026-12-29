// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

func contractPath(r *http.Request) string {
	if _, path, found := strings.Cut(r.Pattern, " "); found {
		return path
	}
	return r.URL.Path
}

func contractMethod(r *http.Request) string {
	if r.Method == http.MethodHead {
		return http.MethodGet
	}
	return r.Method
}

func (c *contract) request(r *http.Request) *failure {
	path := contractPath(r)
	method := contractMethod(r)
	key := method + " " + path
	op, found := c.Paths[path][strings.ToLower(method)]
	if !found {
		return &failure{Status: 404, Code: "NOT_FOUND", Message: "route not found"}
	}
	bad := &failure{Status: 400, Code: "BAD_REQUEST", Message: "request does not match toolbox contract"}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !c.validQuery(key, query) || !op.RequestBody.accepts(r) {
		return bad
	}
	schema := c.bodies[key]
	if schema == nil {
		return nil
	}
	data, readErr := io.ReadAll(io.LimitReader(r.Body, maxRequestBytes+1))
	closeErr := r.Body.Close()
	if readErr != nil || closeErr != nil || len(data) > maxRequestBytes {
		return bad
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	if !json.Valid(data) {
		return bad
	}
	if validationErr := validateJSON(data, schema); validationErr != nil {
		return &failure{Status: 422, Code: "UNPROCESSABLE_ENTITY", Message: "body does not match toolbox contract"}
	}
	return nil
}

func (c *contract) validQuery(key string, query url.Values) bool {
	rules := c.queries[key]
	for name, rule := range rules {
		if rule.required && !query.Has(name) {
			return false
		}
	}
	for name, values := range query {
		rule, exists := rules[name]
		if !exists || len(values) != 1 {
			return false
		}
		// The page-size minimum applies to JSON reads only. The follow
		// handler still parses the limit as an unsigned integer.
		if key == "GET /processes/{id}/logs" && name == "limit" && query.Get("follow") == "true" {
			continue
		}
		if !rule.accepts(values[0]) {
			return false
		}
	}
	return true
}

func (q queryContract) accepts(raw string) bool {
	// Schema validation is the only boundary using dynamic JSON values.
	var value any = raw
	switch q.kind {
	case "boolean":
		if raw != "true" && raw != "false" {
			return false
		}
		value = raw == "true"
	case "integer":
		integer, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return false
		}
		value = integer
	}
	return q.schema.Validate(value) == nil
}

func (body requestBody) accepts(r *http.Request) bool {
	if len(body.Content) == 0 {
		var one [1]byte
		n, err := r.Body.Read(one[:])
		return n == 0 && (err == nil || errors.Is(err, io.EOF))
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return false
	}
	_, supported := body.Content[media]
	return supported && (!body.Required || r.ContentLength != 0)
}
