# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
# shellcheck shell=bash

# Only this task deliberately cancels tools before the server's wait budget.
node /opt/daytona-mcp/mcp-config.cjs --timeout 10000
