/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { OtelApiLike } from './v2/http.js'
import type { SandboxEventsConfig } from './v2/types.js'

/**
 * Configuration shared by both namespaces. Routing per field (also
 * `ROOT_CONFIG_ROUTING`): `apiKey`, `jwtToken`, `otelEnabled` reach v0 and v2;
 * `organizationId`, `otelPackagesDir` and the deprecated `target` are v0-only; `projectId`,
 * `requestTimeoutSeconds`, `maxResponseBytes`, `otelApi`,
 * `connectionPoolMaxsize`, `sharedHub` and `events` are v2-only.
 *
 * `new Daytona(config)` copies the fields: changing the object afterwards has
 * no effect on the client. An unknown field is a `BadRequestError`, and a
 * renamed one names its replacement (`requestTimeout` → `requestTimeoutSeconds`).
 * A top-level `null` field reads as `undefined` (unset); each field says what
 * that means (`sharedHub: null` keeps the default `true`). Inside `events`,
 * `null` means what the v2 `SandboxEventsConfig` says per field:
 * `enabled: null` keeps the default `true`, while
 * `reconcileIntervalSeconds: null` disables the timer.
 * There is no API URL field: `DAYTONA_V2_API_URL` (a regional endpoint or a test environment)
 * selects the v2 endpoint; `DAYTONA_API_URL` belongs to the 0.x SDK: SDK 2.x
 * never routes with it and only warns once when it names a non-Cloud URL.
 */
export type DaytonaConfig = {
  /** Both namespaces. `undefined` or `null` read `DAYTONA_API_KEY` (unless `jwtToken` is set). */
  readonly apiKey?: string | null
  /** Both namespaces. `undefined` or `null` read `DAYTONA_JWT_TOKEN` (unless `apiKey` is set). */
  readonly jwtToken?: string | null
  /** v0 only: scopes a JWT to an organization. `null` is unset. */
  readonly organizationId?: string | null
  /**
   * The v0 client's default region (`v2` takes a per-create `region`).
   * @deprecated Applies only to the v0 namespace. Pass `target` per v0 sandbox
   * create (`d.v0.create({ target })`) or `regionId` per v0 snapshot create
   * instead. Setting it still works and emits a runtime deprecation warning;
   * `null` is unset and emits none.
   */
  readonly target?: string | null
  /** v2 only: scopes a JWT to a project. `undefined` or `null` read `DAYTONA_PROJECT_ID`. */
  readonly projectId?: string | null
  /**
   * v2 only: the total time one ordinary request may take, in seconds
   * (default 60; `0`, or a value above 2,147,483.647 (about 24.8 days), means
   * no limit). Waits and long polls use their own budget,
   * streams are bounded only until their response headers arrive, and file
   * transfers have no total bound but fail once no bytes move for this long
   * (with `0`, transfers are not bounded at all). `undefined` or `null` keep
   * the default.
   */
  readonly requestTimeoutSeconds?: number | null
  /**
   * v2 only: the cap on a response body the SDK holds in memory whole, in
   * bytes (an integer up to `Number.MAX_SAFE_INTEGER`; `undefined` or `null` keep the 1 GiB default, `0` means no limit, and any other value (negative, fractional, boolean, string, too large) is a `BadRequestError`). See the v2
   * `DaytonaConfig.maxResponseBytes`.
   */
  readonly maxResponseBytes?: number | null
  /** Both namespaces. `undefined` or `null` read `DAYTONA_OTEL_ENABLED` (default off). */
  readonly otelEnabled?: boolean | null
  /**
   * v2 only. `undefined` or `null`: the SDK resolves it in Node; a bundled
   * browser app with `otelEnabled` must pass it.
   */
  readonly otelApi?: OtelApiLike | null
  /**
   * v0 only: the absolute path of a directory the v0 client also loads the
   * OpenTelemetry packages from when `otelEnabled` is on, as if a file in it
   * required them (its `node_modules`, then those of its parent directories).
   * The v0 client looks where the SDK is installed first, then here, then
   * from the app's entry script (the file passed to `node`: its directory's
   * `node_modules` and those of its parents); the process working directory
   * is never a location of its own. So a bundle started directly with `node`
   * finds packages installed next to it, or in a parent directory, whatever
   * directory it is started from. Set this, for example to
   * `import.meta.dirname` (`__dirname` in CommonJS), when the app is bundled
   * without keeping the SDK's location and is started by a launcher whose
   * own entry script lives elsewhere (a function runtime, a process manager). Read only from this object, never from the environment. A
   * relative path is a `BadRequestError` when `d.v0` is built. `undefined` or
   * `null` is unset.
   */
  readonly otelPackagesDir?: string | null
  /** v2 only (v0 at the pinned release has no pool-size setting). `undefined` or `null` keep the default. */
  readonly connectionPoolMaxsize?: number | null
  /**
   * v2 only: share the sandbox-state events hub with matching clients
   * (default `true`). `null` keeps the default, unlike Python's
   * `shared_hub=None`, which gives a private hub.
   */
  readonly sharedHub?: boolean | null
  /**
   * v2 only: sandbox-state events hub settings (`SandboxEventsConfig` from
   * `@daytona/sdk/v2`). `undefined` or `null` use the defaults.
   */
  readonly events?: SandboxEventsConfig | null
}
