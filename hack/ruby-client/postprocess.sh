#!/usr/bin/env bash
set -euo pipefail

# Encodes path parameters of generated Ruby API clients as one path segment
# with spaces as %20. The generator uses CGI.escape, which is form encoding: it
# turns a space into "+", and "+" in a URL path is a literal plus, so an id
# with a space would name a different resource than the SDK's hand-built URLs.
# CGI.escape already encodes a literal "+" as %2B, so every "+" left in its
# output stands for a space.
# Usage: postprocess.sh <api-dir>

if [ $# -ne 1 ]; then
  echo "Usage: $0 <api-dir>" >&2
  exit 1
fi

API_DIR="$1"

grep -q "CGI.escape(" "$API_DIR"/*.rb || { echo "ERROR: no CGI.escape path parameters found in $API_DIR" >&2; exit 1; }

sed -i -E "s/CGI\.escape\(([a-z_]+)\.to_s\)/CGI.escape(\1.to_s).gsub('+', '%20')/g" "$API_DIR"/*.rb

if grep -n "CGI.escape(" "$API_DIR"/*.rb | grep -v "\.gsub('+', '%20')"; then
  echo "ERROR: CGI.escape calls left without %20 spaces in $API_DIR" >&2
  exit 1
fi
