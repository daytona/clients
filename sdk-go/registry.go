// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"log/slog"
	"net/http"
	"unicode/utf8"
)

// Registries manages the project's container-registry credentials, which
// image pulls and builds use to reach private registries. Passwords are
// write-only: the API never returns them, and the SDK keeps no copy of one it
// sends. Obtain it from Client.Registries.
type Registries struct{ client *Client }

// Registries returns the project's registry credential service without performing I/O.
func (c *Client) Registries() *Registries { return &Registries{client: c} }

// ListRegistriesOptions selects one page of registry credential metadata.
type ListRegistriesOptions struct {
	// Cursor is the opaque continuation cursor.
	Cursor string
	// Limit is 1–200; zero uses the server default.
	Limit int
}

// SetRegistryOptions states a whole registry credential: the API replaces the
// stored one, so Set sends exactly these fields in one request.
type SetRegistryOptions struct {
	// Username is the registry username, or the IAM role ARN for ecr_role (required).
	Username string
	// Kind is the authentication kind (required): RegistryKindBasic for a
	// plain username and password.
	Kind RegistryKind
	// Password is write-only and never returned. It is required for every kind
	// but ecr_role.
	Password string
	// Description is the description; nil leaves the credential without one.
	Description *string
}

const registryPasswordRequired = "Password is required unless Kind is ecr_role"

// String prints the options with a non-empty Password redacted.
func (o SetRegistryOptions) String() string {
	description := "<nil>"
	if o.Description != nil {
		description = fmt.Sprintf("%q", *o.Description)
	}
	return fmt.Sprintf("{Username:%s Password:%s Kind:%s Description:%s}",
		o.Username, redactedPassword(o.Password), o.Kind, description)
}

// GoString prints the options with the same redaction as String.
// The %#v format uses the redacted form, not Go syntax.
func (o SetRegistryOptions) GoString() string { return o.String() }

// The keys of SetRegistryOptions.LogValue.
const (
	registryLogUsername    = "username"
	registryLogPassword    = "password"
	registryLogKind        = "kind"
	registryLogDescription = "description"
)

// LogValue gives log/slog the options with a non-empty Password redacted.
func (o SetRegistryOptions) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String(registryLogUsername, o.Username),
		slog.String(registryLogPassword, redactedPassword(o.Password)),
		slog.String(registryLogKind, string(o.Kind)),
	}
	if o.Description != nil {
		attrs = append(attrs, slog.String(registryLogDescription, *o.Description))
	}
	return slog.GroupValue(attrs...)
}

// MarshalJSON encodes the options with a non-empty Password redacted; the
// request body Set sends is built separately.
func (o SetRegistryOptions) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Username    string
		Password    string
		Kind        RegistryKind
		Description *string
	}{o.Username, redactedPassword(o.Password), o.Kind, o.Description})
}

func redactedPassword(password string) string {
	if password == "" {
		return ""
	}
	return "***"
}

// List returns exactly one page of registry credential metadata, never
// passwords. Invalid pagination returns ErrBadRequest.
func (r *Registries) List(ctx context.Context, opts *ListRegistriesOptions) (*Page[Registry], error) {
	options := ListRegistriesOptions{}
	if opts != nil {
		options = *opts
	}
	query, err := pageQuery(options.Cursor, options.Limit)
	if err != nil {
		return nil, err
	}
	var raw JSONValue
	request := apiRequest{Path: "/registries", Query: query, Result: &raw}
	if requestErr := r.client.api().do(ctx, request); requestErr != nil {
		return nil, requestErr
	}
	return resourcePage(raw, "registries", parseRegistry)
}

// ListAll lazily traverses registry credential pages, stopping on
// cancellation, an error, a repeated cursor, or when the consumer breaks.
func (r *Registries) ListAll(ctx context.Context, opts *ListRegistriesOptions) iter.Seq2[Registry, error] {
	options := ListRegistriesOptions{}
	if opts != nil {
		options = *opts
	}
	return paginate(ctx, options.Cursor, func(ctx context.Context, cursor string) (*Page[Registry], error) {
		pageOptions := options
		pageOptions.Cursor = cursor
		return r.List(ctx, &pageOptions)
	})
}

// Get fetches one registry credential's metadata by host, never its password.
// ErrNotFound means no credential exists for the host, except on Daytona
// Cloud, which does not serve this read yet: until it does, Get returns
// ErrNotFound even for a credential that exists; use List or ListAll there.
func (r *Registries) Get(ctx context.Context, host string) (*Registry, error) {
	segment, err := pathSegment(host)
	if err != nil {
		return nil, err
	}
	return r.read(ctx, segment)
}

func (r *Registries) read(ctx context.Context, segment string) (*Registry, error) {
	var raw JSONValue
	request := apiRequest{Path: "/registries/" + segment, Result: &raw}
	if requestErr := r.client.api().do(ctx, request); requestErr != nil {
		return nil, requestErr
	}
	result, err := parseRegistry(raw)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// Set creates or replaces the credential for host with exactly the given
// options, in one request, and returns its metadata. Nil opts or invalid
// input (an empty Kind included) returns ErrBadRequest before any request.
func (r *Registries) Set(ctx context.Context, host string, opts *SetRegistryOptions) (*Registry, error) {
	segment, err := pathSegment(host)
	if err != nil {
		return nil, err
	}
	if opts == nil {
		return nil, badRequest("SetRegistryOptions are required")
	}
	options := *opts
	if checkErr := checkSetRegistryOptions(options); checkErr != nil {
		return nil, checkErr
	}
	body := struct {
		Username    string       `json:"username"`
		Kind        RegistryKind `json:"kind"`
		Password    string       `json:"password,omitempty"`
		Description *string      `json:"description,omitempty"`
	}{options.Username, options.Kind, options.Password, options.Description}
	var raw JSONValue
	if requestErr := r.client.api().do(ctx, apiRequest{
		Method: http.MethodPut, Path: "/registries/" + segment, Body: body, Result: &raw,
	}); requestErr != nil {
		return nil, requestErr
	}
	result, err := parseRegistry(raw)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func checkSetRegistryOptions(options SetRegistryOptions) error {
	if builderTrim(options.Username) == "" || !utf8.ValidString(options.Username) {
		return badRequest("Username must be a non-empty UTF-8 string")
	}
	switch options.Kind {
	case RegistryKindBasic, RegistryKindGHCR, RegistryKindGCR, RegistryKindECR, RegistryKindECRRole:
	case RegistryKindUnknown:
		fallthrough
	default:
		return badRequest("Kind must be one of basic, ghcr, gcr, ecr, ecr_role")
	}
	if !utf8.ValidString(options.Password) {
		return badRequest("Password must be a UTF-8 string")
	}
	if options.Description != nil && !utf8.ValidString(*options.Description) {
		return badRequest("Description must be a UTF-8 string")
	}
	if options.Password == "" && options.Kind != RegistryKindECRRole {
		return badRequest(registryPasswordRequired)
	}
	return nil
}

// Delete deletes the credential for host. ErrNotFound is preserved.
func (r *Registries) Delete(ctx context.Context, host string) error {
	segment, err := pathSegment(host)
	if err != nil {
		return err
	}
	return r.client.api().do(ctx, apiRequest{Method: http.MethodDelete, Path: "/registries/" + segment})
}

// String returns a credential-free diagnostic name.
func (r *Registries) String() string { return "daytona.Registries" }

// GoString returns a credential-free diagnostic name.
func (r *Registries) GoString() string { return r.String() }
