// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apitools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/daytona/clients/cli/gen/mcp/apiindex"
	"github.com/daytona/clients/mcp/v2/sandboxtools"
)

const responseByteLimit = 8 << 20

// responseValueLimit bounds the values (objects, arrays and scalars) a JSON
// response may hold: each becomes a node, so 8 MiB of tiny values would
// otherwise take hundreds of MiB. A page the API's limits allow holds a small
// fraction of it, and the output budget shows fewer still.
const responseValueLimit = 1 << 18

// Response is the bounded, credential-filtered API tool result.
type Response struct {
	Status            int             `json:"status"`
	Body              json.RawMessage `json:"body,omitempty"`
	BodyText          string          `json:"body_text,omitempty"`
	ETag              string          `json:"etag,omitempty"`
	NextCursor        string          `json:"next_cursor,omitempty"`
	Truncated         bool            `json:"truncated,omitempty"`
	OmittedItems      int             `json:"omitted_items,omitempty"`
	OmittedProperties int             `json:"omitted_properties,omitempty"`
	Notes             []string        `json:"notes,omitempty"`
	TraceID           string          `json:"trace_id,omitempty"`
	schema            *apiindex.Schema
}

// ResponseError identifies a local refusal without exposing upstream content.
type ResponseError struct {
	Code    string
	Message string
}

func (e *ResponseError) Error() string     { return e.Message }
func (e *ResponseError) ErrorCode() string { return e.Code }

// readResponse leaves body ownership with its caller.
func readResponse(resp *http.Response, op apiindex.Operation) (Response, error) {
	out := Response{Status: resp.StatusCode, ETag: resp.Header.Get("ETag"), TraceID: resp.Header.Get("X-Daytona-Trace-ID")}
	if out.TraceID == "" {
		out.TraceID = resp.Header.Get("X-Trace-ID")
	}
	out.ETag = scrubUpstream(resp, out.ETag)
	out.TraceID = scrubUpstream(resp, out.TraceID)
	out.schema = op.Responses[strconv.Itoa(resp.StatusCode)]
	if out.schema == nil {
		out.schema = op.Responses[strconv.Itoa(resp.StatusCode/100)+"XX"]
	}
	if out.schema == nil {
		out.schema = op.Responses["default"]
	}
	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	// A JSON contract cannot bypass filtering by answering with a text media type.
	isJSON := out.schema != nil || strings.EqualFold(media, "application/json") || strings.HasSuffix(strings.ToLower(media), "+json")
	raw, err := io.ReadAll(io.LimitReader(resp.Body, responseByteLimit+1))
	if err != nil && !errors.Is(err, sandboxtools.ErrBodyLimit) {
		return Response{}, fmt.Errorf("read API response: %w", err)
	}
	if len(raw) > responseByteLimit || errors.Is(err, sandboxtools.ErrBodyLimit) {
		if isJSON {
			return Response{}, &ResponseError{"RESPONSE_TOO_LARGE", "API JSON response exceeds 8 MiB; use a smaller limit or narrower filters"}
		}
		raw, out.Truncated = raw[:min(len(raw), responseByteLimit)], true
	}
	if !isJSON {
		out.BodyText = scrubUpstream(resp, strings.ToValidUTF8(string(raw), "\uFFFD"))
		return fitResponse(out)
	}
	if len(bytes.TrimSpace(raw)) == 0 && (resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusResetContent) {
		return fitResponse(out)
	}
	root, err := parseResponseJSON(raw)
	if err != nil {
		return Response{}, err
	}
	out.OmittedProperties = filterResponseNode(root, schemaSet{out.schema}, schemaSet{out.schema})
	scrubResponseNode(resp, root)
	if out.OmittedProperties > 0 {
		out.Notes = append(out.Notes, "Undeclared response properties were omitted; a newer server release may show them.")
	}
	out.Body = root.appendJSON(nil)
	out.NextCursor = nodeString(root.object["next_cursor"])
	return fitResponse(out)
}

type responseNode struct {
	kind   byte
	scalar json.RawMessage
	object map[string]*responseNode
	array  []*responseNode
}

func parseResponseJSON(raw []byte) (*responseNode, error) {
	if err := checkJSONDepth(raw); err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, &ResponseError{"INVALID_RESPONSE", "API returned malformed JSON"}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	budget := responseValueLimit
	node, err := decodeResponseNode(dec, &budget)
	var refused *ResponseError
	if errors.As(err, &refused) {
		return nil, refused
	}
	if err != nil {
		return nil, fmt.Errorf("decode API response: %w", err)
	}
	return node, nil
}

// checkJSONDepth runs before decoding any upstream JSON, including error bodies.
// Syntax validation remains the caller's decoder's responsibility.
func checkJSONDepth(data []byte) error {
	depth, quoted, escaped := 0, false, false
	for _, c := range data {
		if quoted {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				quoted = false
			}
			continue
		}
		switch c {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			if depth > 1000 {
				return &ResponseError{"INVALID_RESPONSE", "API JSON response exceeds the maximum depth of 1000"}
			}
		case '}', ']':
			depth--
		}
	}
	return nil
}

func decodeResponseNode(dec *json.Decoder, budget *int) (*responseNode, error) {
	if *budget--; *budget < 0 {
		return nil, &ResponseError{"RESPONSE_TOO_LARGE", fmt.Sprintf(
			"API JSON response holds more than %d values; use a smaller limit or narrower filters", responseValueLimit)}
	}
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	n := &responseNode{}
	switch value := token.(type) {
	case json.Delim:
		n.kind = byte(value)
		if value == '{' {
			n.object = make(map[string]*responseNode)
		}
		for dec.More() {
			var key string
			if value == '{' {
				keyToken, keyErr := dec.Token()
				if keyErr != nil {
					return nil, keyErr
				}
				var ok bool
				key, ok = keyToken.(string)
				if !ok {
					return nil, &ResponseError{"INVALID_RESPONSE", "API returned an invalid object key"}
				}
			}
			child, childErr := decodeResponseNode(dec, budget)
			if childErr != nil {
				return nil, childErr
			}
			if value == '{' {
				n.object[key] = child
			} else {
				n.array = append(n.array, child)
			}
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
	case string:
		n.kind = '"'
		n.scalar, err = json.Marshal(value)
	case json.Number:
		n.kind, n.scalar = '0', json.RawMessage(value)
	case bool:
		n.kind, n.scalar = 'b', json.RawMessage(strconv.FormatBool(value))
	case nil:
		n.kind, n.scalar = 'n', json.RawMessage("null")
	default:
		return nil, &ResponseError{"INVALID_RESPONSE", "API returned an unsupported JSON value"}
	}
	return n, err
}

func nodeString(n *responseNode) string {
	if n == nil || n.kind != '"' {
		return ""
	}
	var value string
	if err := json.Unmarshal(n.scalar, &value); err != nil {
		return ""
	}
	return value
}
