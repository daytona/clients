#!/usr/bin/env bash
set -euo pipefail

# Sets custom User-Agent in generated Java API clients using the project version,
# and turns redirects off in the OkHttp client they build (no-redirects.sh).
# Usage: postprocess.sh <project-root> <client-name>

if [ $# -lt 2 ]; then
  echo "Usage: $0 <project-root> <client-name>" >&2
  exit 1
fi

PROJECT_ROOT="$1"
CLIENT_NAME="$2"
API_CLIENT=$(find "$PROJECT_ROOT/src" -name "ApiClient.java" -path "*/client/ApiClient.java" | head -1)

if [ -z "$API_CLIENT" ] || [ ! -f "$API_CLIENT" ]; then
  echo "ERROR: ApiClient.java not found in $PROJECT_ROOT" >&2
  exit 1
fi

VERSION=$(grep "^version" "$PROJECT_ROOT/build.gradle" | sed "s/version = '//" | sed "s/'//")
sed -i "s|setUserAgent(\"OpenAPI-Generator/[^\"]*\")|setUserAgent(\"${CLIENT_NAME}/${VERSION}\")|" "$API_CLIENT"

bash "$(dirname "${BASH_SOURCE[0]}")/no-redirects.sh" "$API_CLIENT"

# Keep the Java entry points used before push access gained the optional regionId.
if [ "$CLIENT_NAME" = "api-client-java" ]; then
  STORAGE_API="${API_CLIENT%/*}/api/ObjectStorageApi.java"
  LEGACY_SIGNATURE='getPushAccess(@javax.annotation.Nullable String xDaytonaOrganizationID)'
  if ! grep -Fq "$LEGACY_SIGNATURE" "$STORAGE_API"; then
    sed -i '/^public class ObjectStorageApi {$/r /dev/stdin' "$STORAGE_API" <<'JAVA'
    public StorageAccessDto getPushAccess(@javax.annotation.Nullable String xDaytonaOrganizationID) throws ApiException {
        return getPushAccess(xDaytonaOrganizationID, null);
    }

    public ApiResponse<StorageAccessDto> getPushAccessWithHttpInfo(@javax.annotation.Nullable String xDaytonaOrganizationID) throws ApiException {
        return getPushAccessWithHttpInfo(xDaytonaOrganizationID, null);
    }

    public okhttp3.Call getPushAccessCall(@javax.annotation.Nullable String xDaytonaOrganizationID, final ApiCallback<?> callback) throws ApiException {
        return getPushAccessCall(xDaytonaOrganizationID, null, callback);
    }

    public okhttp3.Call getPushAccessAsync(@javax.annotation.Nullable String xDaytonaOrganizationID, final ApiCallback<StorageAccessDto> callback) throws ApiException {
        return getPushAccessAsync(xDaytonaOrganizationID, null, callback);
    }

JAVA
    grep -Fq "$LEGACY_SIGNATURE" "$STORAGE_API" || { echo "ERROR: could not preserve push access overloads" >&2; exit 1; }
  fi
fi

echo "Postprocessed Java client at $PROJECT_ROOT (User-Agent: ${CLIENT_NAME}/${VERSION})"
