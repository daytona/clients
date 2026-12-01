// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: AGPL-3.0

package creds

import "errors"

var errAccess = errors.New("sandbox token response has no usable expiry or credential")
