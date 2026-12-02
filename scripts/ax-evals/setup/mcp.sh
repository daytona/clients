# Copyright Daytona Platforms Inc.
# SPDX-License-Identifier: Apache-2.0
# shellcheck shell=bash

# The trusted harness has embedded the helpers and built the CLI from the PR head.
install_node
install -m 0755 /opt/daytona-mcp/mcp-launch.sh /opt/daytona-mcp/launch.sh
node /opt/daytona-mcp/mcp-config.cjs
# Fail setup rather than evaluating a CLI build without the MCP command.
/opt/daytona-cli/bin/daytona mcp --help >/dev/null
t "MCP stdio launcher ready"
