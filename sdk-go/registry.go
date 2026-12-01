// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"errors"
	"fmt"
	"iter"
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

// SetRegistryOptions controls creation or replacement of a registry credential.
type SetRegistryOptions struct {
	// Username is the registry username, or the IAM role ARN for ecr_role (required).
	Username string
	// Password is write-only and never returned. It is required for every kind
	// but ecr_role.
	Password string
	// Kind is the authentication kind. Empty keeps the stored kind of an
	// existing credential; a new credential defaults to basic.
	Kind RegistryKind
	// Description replaces the description; a pointer to "" clears it. Nil
	// keeps the stored description. An empty Kind or a nil Description reads
	// the stored credential first (one more request, not atomic with the
	// write; an error from it other than ErrNotFound fails the call).
	Description *string
}

const registryPasswordRequired = "Password is required unless Kind is ecr_role"

// String prints the options with a non-empty Password redacted.
func (o SetRegistryOptions) String() string {
	type plain SetRegistryOptions
	value := plain(o)
	if value.Password != "" {
		value.Password = "***"
	}
	description := "<nil>"
	if value.Description != nil {
		description = fmt.Sprintf("%q", *value.Description)
	}
	return fmt.Sprintf("{Username:%s Password:%s Kind:%s Description:%s}",
		value.Username, value.Password, value.Kind, description)
}

// GoString prints the options with the same redaction as String.
// The %#v format uses the redacted form, not Go syntax.
func (o SetRegistryOptions) GoString() string { return o.String() }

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
// ErrNotFound means no credential exists for the host.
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

// Set creates or replaces the credential for host and returns its metadata.
// Nil opts or invalid input returns ErrBadRequest before any request.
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
	kind, description, err := r.restated(ctx, segment, string(options.Kind), options.Description)
	if err != nil {
		return nil, err
	}
	if options.Password == "" && kind != string(RegistryKindECRRole) {
		return nil, badRequest(registryPasswordRequired)
	}
	body := struct {
		Username    string  `json:"username"`
		Kind        string  `json:"kind,omitempty"`
		Password    string  `json:"password,omitempty"`
		Description *string `json:"description,omitempty"`
	}{options.Username, kind, options.Password, description}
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
	case "", RegistryKindBasic, RegistryKindGHCR, RegistryKindGCR, RegistryKindECR, RegistryKindECRRole:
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
	if options.Password == "" && options.Kind != "" && options.Kind != RegistryKindECRRole {
		return badRequest(registryPasswordRequired)
	}
	return nil
}

// restated fills an empty kind or a nil description from the stored
// credential: the API replaces the whole credential, so what the caller did
// not restate is kept. ErrNotFound alone permits a new credential.
func (r *Registries) restated(
	ctx context.Context, segment, kind string, description *string,
) (string, *string, error) {
	if kind != "" && description != nil {
		return kind, description, nil
	}
	stored, err := r.read(ctx, segment)
	switch {
	case errors.Is(err, ErrNotFound):
		return kind, description, nil
	case err != nil:
		return "", nil, err
	}
	if kind == "" {
		kind = stored.RawKind
	}
	if description == nil {
		description = stored.Description
	}
	return kind, description, nil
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
