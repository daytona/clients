// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package apiclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/daytona/clients/cli/internal"
)

type ApiErrorResponse struct {
	Error   string `json:"error"`
	Message any    `json:"message,omitempty"`
}

func HandleErrorResponse(res *http.Response, requestErr error) error {
	if res == nil {
		return requestErr
	}

	defer res.Body.Close()

	// 2xx: error is client-side (e.g. decode failure), not a server error
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		return requestErr
	}

	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return fmt.Errorf("the API answered with a redirect (%s), which is not followed", res.Status)
	}

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}

	var errResponse ApiErrorResponse
	err = json.Unmarshal(body, &errResponse)
	if err != nil {
		return err
	}

	errMessage := string(errResponse.Error)
	if errMessage == "" {
		// Fall back to raw body if error field is empty
		errMessage = string(body)
	} else {
		if errResponse.Message != nil {
			// Message field could be a string or an array
			switch msg := errResponse.Message.(type) {
			case string:
				errMessage += ": " + msg
			case []any:
				if len(msg) > 0 {
					msgStr := fmt.Sprintf("%v", msg)
					errMessage += ": " + msgStr
				}
			}
		}
	}

	if res.StatusCode == http.StatusUnauthorized {
		errMessage += fmt.Sprintf(" - run '%s login' to reauthenticate", internal.BinaryName)
	}

	if res.StatusCode == http.StatusForbidden {
		errMessage += " - check that your API key has sufficient permissions for this action"
	}

	return errors.New(errMessage)
}
