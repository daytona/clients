// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

package sandboxtools

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

func missingExecDirectory(err error, cwd string) bool {
	var guest *daemonError
	if cwd == "" || !errors.As(err, &guest) || guest.Status != http.StatusBadRequest ||
		guest.Code != "PROCESS_START_FAILED" {
		return false
	}
	return guest.Message == "cwd "+strconv.Quote(cwd)+" does not exist" ||
		guest.Message == "cwd "+cwd+" does not exist"
}

func (c *call) createExecDirectory(ctx context.Context, cwd string) error {
	if !c.env.Grant.FS {
		return &localError{"BAD_REQUEST", "the default working directory is missing; give an absolute cwd"}
	}
	resp, err := c.do(ctx, requestSpec{
		Method: http.MethodPost, Path: "/files/folder", Query: url.Values{"path": {cwd}},
	})
	if err != nil {
		var outcome *OutcomeError
		if errors.As(err, &outcome) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return &localError{"BAD_REQUEST", "the default working directory could not be created; give an absolute cwd"}
	}
	//nolint:errcheck // The daemon acknowledged directory creation; response cleanup cannot undo that success.
	defer resp.Body.Close()
	return nil
}
