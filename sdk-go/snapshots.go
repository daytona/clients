// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"iter"
	"net/http"
	"slices"
)

// Snapshots manages saved sandbox memory and disk. Obtain it with
// Client.Snapshots. Its methods are safe for concurrent use.
type Snapshots struct{ client *Client }

// Snapshots returns the client's snapshot service.
func (c *Client) Snapshots() *Snapshots { return &Snapshots{client: c} }

// ListSnapshotsOptions filters one snapshot page. Zero values use defaults.
type ListSnapshotsOptions struct {
	// Cursor is the opaque continuation cursor.
	Cursor string
	// Limit is 1–200; zero uses the server default.
	Limit int
	// Name filters by snapshot name.
	Name string
	// SandboxID filters by the captured sandbox.
	SandboxID string
	// Regions filters by snapshot home region (region_id). Values combine with
	// OR, and broader regions (such as "us" or "earth") expand server-side to
	// their child regions. A nil slice omits the filter; a non-nil empty slice
	// or an entry that is empty, contains a comma, or is invalid UTF-8 returns
	// ErrBadRequest. Filtering by region requires snapshot search and never
	// falls back to GET /snapshots.
	Regions []string
}

// List returns one page of snapshot values, preferring eventually consistent
// search and falling back only on 404 or SEARCH_NOT_CONFIGURED. When Regions is
// set, List requires search and never falls back to GET /snapshots.
func (s *Snapshots) List(ctx context.Context, opts *ListSnapshotsOptions) (*Page[Snapshot], error) {
	options := ListSnapshotsOptions{}
	if opts != nil {
		options = *opts
	}
	query, err := pageQuery(options.Cursor, options.Limit)
	if err != nil {
		return nil, err
	}
	if err = artifactFilters(query, options.Name, options.SandboxID); err != nil {
		return nil, err
	}
	if err = regionQueryValues(query, options.Regions); err != nil {
		return nil, err
	}
	var raw JSONValue
	if options.Regions != nil {
		err = s.client.api().do(ctx, apiRequest{
			Method: http.MethodGet, Path: "/snapshots/search", Query: query, Result: &raw,
		})
		if err == nil {
			s.client.snapshotSearchFallback.Store(false)
		} else if isSearchNotServed(err) {
			s.client.snapshotSearchFallback.Store(true)
		}
	} else {
		reader := artifactListReader{s.client, "/snapshots", &s.client.snapshotSearchFallback}
		raw, err = reader.read(ctx, query)
	}
	if err != nil {
		return nil, err
	}
	return artifactPage(raw, "snapshots", func(raw JSONValue) (Snapshot, error) {
		snapshot, parseErr := parseSnapshot(raw)
		if parseErr != nil {
			return Snapshot{}, parseErr
		}
		return *snapshot, nil
	})
}

// ListAll lazily visits snapshot pages until exhaustion, a repeated cursor,
// an error, cancellation or an early consumer break.
func (s *Snapshots) ListAll(ctx context.Context, opts *ListSnapshotsOptions) iter.Seq2[Snapshot, error] {
	options := ListSnapshotsOptions{}
	if opts != nil {
		options = *opts
		options.Regions = slices.Clone(opts.Regions)
	}
	return paginate(ctx, options.Cursor, func(ctx context.Context, cursor string) (*Page[Snapshot], error) {
		pageOptions := options
		pageOptions.Cursor = cursor
		return s.List(ctx, &pageOptions)
	})
}

// Get reads a snapshot by ID or name. "search" must be read by ID instead.
// A failed/error snapshot is returned for inspection, even when waiting.
func (s *Snapshots) Get(ctx context.Context, id string, opts *GetArtifactOptions) (*Snapshot, error) {
	path, err := artifactPath("/snapshots", id)
	if err != nil {
		return nil, err
	}
	reader := artifactReader[*Snapshot]{s.client, path, parseSnapshot}
	return reader.get(ctx, opts)
}

// Delete deletes a snapshot by ID or name. Missing snapshots return ErrNotFound.
// While the only sandboxes still referencing the snapshot are being deleted,
// the API refuses with CodeSandboxTransitionInProgress, which Delete retries
// for up to 30 seconds (honouring its retry hint), or, on an API that does not
// send that code for deletes yet, a plain ErrConflict. A plain ErrConflict,
// which is also the answer while a live sandbox still references the snapshot,
// returns at once; right after Sandbox.Delete, retry it after a moment.
func (s *Snapshots) Delete(ctx context.Context, id string) error {
	segment, err := pathSegment(id)
	if err != nil {
		return err
	}
	_, err = s.client.retrySandboxTransition(ctx, apiRequest{Method: http.MethodDelete, Path: "/snapshots/" + segment})
	return err
}
