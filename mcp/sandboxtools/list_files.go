// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"sort"
	"strconv"
)

type listFilesInput struct {
	Path  string      `json:"path"`
	Depth wholeNumber `json:"depth"`
}

type directoryOutput struct {
	Path           string           `json:"path"`
	Entries        []directoryEntry `json:"entries"`
	OmittedEntries int              `json:"omitted_entries"`
	Truncated      bool             `json:"truncated"`
	Note           string           `json:"note,omitempty"`
}

type directoryEntry struct {
	Path       string `json:"path"`
	Type       string `json:"type"`
	Size       int64  `json:"size"`
	ModifiedAt string `json:"modified_at"`
	depth      int
}

func init() { handlers["sandbox_list_files"] = listFiles }

func listFiles(ctx context.Context, c *call, raw json.RawMessage) Result {
	input := listFilesInput{Depth: 1}
	if err := decodeArgs(raw, &input); err != nil {
		return c.failure(err)
	}
	var target guestPath
	if input.Path != "" {
		var err error
		target, err = parsePath(input.Path, 4096)
		if err != nil {
			return c.failure(err)
		}
	}
	absolute, err := c.resolvePath(ctx, target)
	if err != nil {
		return c.failure(err)
	}
	reason := ""
	for depth := int(input.Depth); depth >= 1; depth-- {
		output, listingErr := c.directory(ctx, absolute, depth)
		if listingErr == nil {
			if depth != int(input.Depth) {
				output.Truncated = true
				output.Note = "The daemon refused the deeper listing (" + reason +
					"); returned depth " + strconv.Itoa(depth) +
					". Request a narrower path or a smaller depth."
			}
			return structuredResult(fitDirectoryOutput(output))
		}
		if depth == 1 || !shallowerListing(listingErr) {
			return c.failure(listingErr)
		}
		reason = clipError(listingErr.Error(), 500)
	}
	return toolError("BAD_REQUEST", "depth must be between 1 and 3")
}

func shallowerListing(err error) bool {
	var guest *daemonError
	if !errors.As(err, &guest) {
		return false
	}
	return guest.Status == 400 || guest.Status == 403 || (guest.Status == 404 && guest.Code == "FILE_NOT_FOUND")
}

func (c *call) directory(ctx context.Context, path string, depth int) (result directoryOutput, resultErr error) {
	resp, err := c.do(ctx, requestSpec{
		Path: "/files", Query: url.Values{"path": {path}, "depth": {strconv.Itoa(depth)}}, Limit: fileLimit,
	})
	if err != nil {
		return directoryOutput{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, resp.Body.Close()) }()
	scanner := newJSONScanner(resp.Body)
	entries := make(entryHeap, 0, 500)
	count := 0
	err = scanner.array(func() error {
		// One entry holds a path and, for a link, its target, each up to 4 KiB
		// and six times that when every byte is JSON-escaped.
		raw, scanErr := scanner.value(64 << 10)
		if scanErr != nil {
			return scanErr
		}
		entry, parseErr := parseDirectoryEntry(raw, path, c.env.OS)
		if parseErr != nil {
			return parseErr
		}
		count++
		if len(entries) < 500 {
			heap.Push(&entries, entry)
		} else if compareEntries(entry, entries[0]) < 0 {
			entries[0] = entry
			heap.Fix(&entries, 0)
		}
		return nil
	})
	if errors.Is(err, ErrBodyLimit) {
		return directoryOutput{}, &localError{"PAYLOAD_TOO_LARGE", "listing exceeds 64 MiB; request a narrower path"}
	}
	if err != nil {
		return directoryOutput{}, err
	}
	if finishErr := scanner.finish(); finishErr != nil {
		return directoryOutput{}, finishErr
	}
	slices.SortFunc(entries, compareEntries)
	output := directoryOutput{Path: path, Entries: entries, OmittedEntries: count - len(entries)}
	return output, nil
}

// fitDirectoryOutput keeps the longest prefix of the sorted entries that fits
// the result budget, and marks a listing that omits entries. Every shorter
// prefix carries the truncation note, which the whole listing may not, so the
// whole listing is tried first; among the shorter prefixes the encoding grows
// with every kept entry, so a binary search finds the longest in a
// logarithmic number of encodings.
func fitDirectoryOutput(output directoryOutput) directoryOutput {
	prefix := func(kept int) directoryOutput {
		fitted := output
		fitted.Entries = output.Entries[:kept]
		fitted.OmittedEntries = output.OmittedEntries + len(output.Entries) - kept
		if fitted.OmittedEntries > 0 {
			fitted.Truncated = true
			if fitted.Note == "" {
				fitted.Note = "Some entries were omitted; request a narrower path or a smaller depth."
			}
		}
		return fitted
	}
	if whole := prefix(len(output.Entries)); withinJSONBudget(whole) {
		return whole
	}
	tooLarge := sort.Search(len(output.Entries), func(kept int) bool { return !withinJSONBudget(prefix(kept)) })
	return prefix(max(tooLarge-1, 0))
}
