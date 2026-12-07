// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package daytona

import (
	"context"
	"iter"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Images manages reusable sandbox images. Obtain it with Client.Images.
// Its methods are safe for concurrent use.
type Images struct{ client *Client }

// Images returns the client's image service.
func (c *Client) Images() *Images { return &Images{client: c} }

// ImagePlatformFilter selects platform-provided images. Only the defined
// constants are accepted; empty omits the filter.
type ImagePlatformFilter string

const (
	// ImagePlatformOnly selects platform images.
	ImagePlatformOnly ImagePlatformFilter = "true"
	// ImagePlatformExclude selects project images.
	ImagePlatformExclude ImagePlatformFilter = "false"
	// ImagePlatformAny selects both kinds.
	ImagePlatformAny ImagePlatformFilter = "any"
)

// ListImagesOptions filters one page of images. Zero values use server defaults.
type ListImagesOptions struct {
	// Cursor is the opaque continuation cursor.
	Cursor string
	// Limit is 1–200; zero uses the server default.
	Limit int
	// Name filters by image name.
	Name string
	// Anonymous selects unnamed images; nil uses the server default (false).
	Anonymous *bool
	// SandboxID filters captures of this sandbox.
	SandboxID string
	// Platform selects platform or project images; unknown values return ErrBadRequest.
	Platform ImagePlatformFilter
	// Regions filters images by home region (region_id) using any-of matching.
	// Broader region values (such as "us" or "earth") are expanded server-side.
	// A nil slice omits the filter; a non-nil empty slice or an entry that is
	// empty, contains a comma, or is invalid UTF-8 returns ErrBadRequest.
	// Setting Regions requires the search endpoint and does not fall back to
	// GET /images.
	Regions []string
}

// List returns one page of image values, preferring eventually consistent search
// and falling back only on 404 or SEARCH_NOT_CONFIGURED when Regions is nil.
// Setting Regions queries /images/search directly without falling back to
// GET /images. Get reads new images immediately.
func (s *Images) List(ctx context.Context, opts *ListImagesOptions) (*Page[Image], error) {
	options := ListImagesOptions{}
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
	if options.Anonymous != nil {
		query.Set("anonymous", strconv.FormatBool(*options.Anonymous))
	}
	switch options.Platform {
	case "":
	case ImagePlatformOnly, ImagePlatformExclude, ImagePlatformAny:
		query.Set("platform", string(options.Platform))
	default:
		return nil, badRequest(`Platform must be "true", "false" or "any"`)
	}
	if err = regionQueryValues(query, options.Regions); err != nil {
		return nil, err
	}
	var raw JSONValue
	if options.Regions != nil {
		err = s.client.api().do(ctx, apiRequest{
			Method: http.MethodGet, Path: "/images/search", Query: query, Result: &raw,
		})
		if err == nil {
			s.client.imageSearchFallback.Store(false)
		} else if isSearchNotServed(err) {
			s.client.imageSearchFallback.Store(true)
		}
	} else {
		reader := artifactListReader{s.client, "/images", &s.client.imageSearchFallback}
		raw, err = reader.read(ctx, query)
	}
	if err != nil {
		return nil, err
	}
	return artifactPage(raw, "images", func(raw JSONValue) (Image, error) {
		image, parseErr := parseImage(raw)
		if parseErr != nil {
			return Image{}, parseErr
		}
		return *image, nil
	})
}

// ListAll lazily visits all image pages, stopping on cancellation, a repeated
// cursor, or when the consumer breaks. Options are copied at the call.
func (s *Images) ListAll(ctx context.Context, opts *ListImagesOptions) iter.Seq2[Image, error] {
	options := ListImagesOptions{}
	if opts != nil {
		options = *opts
		if opts.Anonymous != nil {
			value := *opts.Anonymous
			options.Anonymous = &value
		}
		options.Regions = slices.Clone(opts.Regions)
	}
	return paginate(ctx, options.Cursor, func(ctx context.Context, cursor string) (*Page[Image], error) {
		pageOptions := options
		pageOptions.Cursor = cursor
		return s.List(ctx, &pageOptions)
	})
}

// Get fetches an image by ID or name. The reserved name "search" is refused;
// use its ID instead. With a wait, failed/error observations are returned,
// not raised; Pull and BuildAndWait raise ImageBuildFailedError instead.
func (s *Images) Get(ctx context.Context, id string, opts *GetArtifactOptions) (*Image, error) {
	path, err := artifactPath("/images", id)
	if err != nil {
		return nil, err
	}
	reader := artifactReader[*Image]{s.client, path, parseImage}
	return reader.get(ctx, opts)
}

// Delete deletes an image by ID or name. A missing image returns ErrNotFound.
// While the only sandboxes still using the image are being deleted, the API
// refuses with CodeSandboxTransitionInProgress, which Delete retries for up to
// 30 seconds (honouring its retry hint), or, on an API that does not send that
// code for deletes yet, a plain ErrConflict. A plain ErrConflict, which is also
// the answer while a live sandbox still uses the image, returns at once; right
// after Sandbox.Delete, retry it after a moment.
func (s *Images) Delete(ctx context.Context, id string) error {
	segment, err := pathSegment(id)
	if err != nil {
		return err
	}
	_, err = s.client.retrySandboxTransition(ctx, apiRequest{Method: http.MethodDelete, Path: "/images/" + segment})
	return err
}

// Promote names an anonymous image, making it permanent. It does not rename
// named images. Name conflicts and reserved prefixes are reported by the API.
// A blank or invalid UTF-8 name returns ErrBadRequest before any request.
// The image is then read again by the ID the promotion answered with, so the
// result reports its current state (regions included), as Get does. The name
// is applied once the promotion succeeds; a failed read afterwards returns its
// error.
func (s *Images) Promote(ctx context.Context, id, name string) (*Image, error) {
	segment, err := pathSegment(id)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(name) == "" || !utf8.ValidString(name) {
		return nil, badRequest("name must be a non-empty UTF-8 string")
	}
	var raw JSONValue
	err = s.client.api().do(ctx, apiRequest{
		Method: http.MethodPatch, Path: "/images/" + segment,
		Body: struct {
			Name string `json:"name"`
		}{name}, Result: &raw,
	})
	if err != nil {
		return nil, err
	}
	promoted, err := parseImage(raw)
	if err != nil {
		return nil, err
	}
	// By ID: the caller's value may be a name (even "search", which Get
	// refuses). Checked as a response ID before the read.
	if err = checkResponseID(promoted.ID); err != nil {
		return nil, err
	}
	segment, err = pathSegment(promoted.ID)
	if err != nil {
		return nil, err
	}
	var current JSONValue
	if err = s.client.api().do(ctx, apiRequest{Path: "/images/" + segment, Result: &current}); err != nil {
		return nil, err
	}
	return parseImage(current)
}
