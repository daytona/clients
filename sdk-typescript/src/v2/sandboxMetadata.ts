/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { artifactRefOf } from './Image.js'
import { checkDesktopResponse, parseDesktop } from './desktop.js'
import { regionOf } from './events.js'
import { SandboxClass as SANDBOX_CLASSES } from './gen/api-enums.js'
import { parseSandboxLifecycle, sandboxState } from './http.js'
import { mibToGib, observedMib } from './resources.js'
import { badRequest } from './options.js'
import { isBlank } from './pyText.js'
import { usablePathId } from './pathSegment.js'
import { arrayOf, checkResponse, nested } from './responseFields.js'
import type { ResponseFields } from './responseFields.js'
import type { ImageRef, MacBootMode, MacDevelopment, SandboxClass, SandboxDto, SandboxHandleJSON, SandboxInfo, SandboxLifecycle } from './types.js'

/** The handle's current observation; only the handle updates this storage. */
export type SandboxMetadata = {
  -readonly [K in keyof Omit<SandboxHandleJSON, 'sandboxId' | 'memoryMib' | 'memoryMaxMib' | 'diskMib' | 'diskMaxMib'>]: SandboxHandleJSON[K]
} & {
  macBootMode: MacBootMode | undefined
  macDevelopment: MacDevelopment | undefined
  sshGatewayHost: string | undefined
  sshGatewayPort: number | undefined
  startPending: boolean | undefined
  /** The wire `last_error`, verbatim. */
  lastError: string | undefined
  startTimeoutAt: string | undefined
  version: number | undefined
  caCertificateFingerprints: readonly string[] | undefined
}

export function isSandboxInfo(value: SandboxDto | SandboxInfo): value is SandboxInfo {
  return 'sandboxId' in value
}

function sandboxClass(value: string | undefined): SandboxClass | 'unknown' | undefined {
  if (value === undefined) return undefined
  return SANDBOX_CLASSES.find((known) => known === value) ?? 'unknown'
}

function region(id: string, explicit: string | undefined): string | undefined {
  const inferred = regionOf(id)
  return explicit || (inferred === '_' ? undefined : inferred)
}

/**
 * A label map from the API: absent or null is no labels; a value that is not
 * a string is a malformed response (`BadRequestError` naming the label), never
 * silently dropped, as in Python.
 */
export function parseLabels(value: unknown, what = 'sandbox'): Readonly<Record<string, string>> {
  if (value === undefined || value === null) return Object.freeze({})
  if (typeof value !== 'object' || Array.isArray(value)) throw badRequest(`${what} response has a labels that is not an object`)
  const entries = Object.entries(value)
  for (const [key, label] of entries) {
    if (typeof label !== 'string') throw badRequest(`${what} response has a labels.${key} that is not a string`)
  }
  return Object.freeze(Object.fromEntries(entries) as Record<string, string>)
}

const ARTIFACT_REF: ResponseFields = { id: 'string', name: 'string?' }

// The contract fields the handle reads, required ones without `?` (Python
// validates the same body against the generated model). An empty
// `region_id` is derived from the id, as in Python; a missing one is malformed.
// The detail's lifecycle policy, field by field as Python checks it: integers
// of any width, actions any string (an unknown one kept), the activity source
// a string and the deadlines RFC 3339 timestamps. Unknown fields pass.
const LIFECYCLE_POLICY: ResponseFields = {
  wake_on_request: 'boolean',
  timeout_seconds: 'integer?', idle_expiry_seconds: 'integer?', on_timeout: 'string?', on_idle_timeout: 'string?',
  timeout_at: 'timestamp?', idle_timeout_at: 'timestamp?', last_activity_at: 'timestamp?', last_activity_source: 'string?',
}

const SANDBOX: ResponseFields = {
  id: 'string', class: 'string', name: 'string', status: 'string', cpu: 'number', cores_max: 'number',
  memory_mib: 'integer', disk_mib: 'integer',
  port_map: arrayOf(nested({ host_port: 'integer', vm_port: 'integer', proto: 'string' })),
  region_id: 'string', memory_max_mib: 'integer?', disk_max_mib: 'integer?', labels: 'object?',
  image: nested(ARTIFACT_REF, true), snapshot: nested(ARTIFACT_REF, true), error: 'string?', mac_boot_mode: 'string?',
  image_build_id: 'string?', persistent: 'boolean?', kvm: 'boolean?', user: 'string?', spot: 'boolean?', spot_evicted_at: 'timestamp?', gpu_count: 'int32?', gpu_type: 'string?',
  lifecycle_policy: nested(LIFECYCLE_POLICY, true), forked_from: 'string?', reservation_id: 'string?', toolbox_proxy_url: 'string?',
  created_at: 'timestamp?', updated_at: 'timestamp?', started_at: 'timestamp?', stopped_at: 'timestamp?',
  last_activity_at: 'timestamp?', create_timeout_at: 'timestamp?', ssh_gateway_host: 'string?', ssh_gateway_port: 'int32?',
  start_pending: 'boolean?', last_error: 'string?', start_timeout_at: 'timestamp?', version: 'integer?',
  ca_certificate_fingerprints: arrayOf('string', true),
  mac_development: nested({
    pause_limit_seconds: 'integer', pause_deadline_at: 'timestamp?', runner_build: 'string?',
    base_digest: 'string?', boot_step: 'string?', boot_outcome: 'string?',
  }, 'omittable'),
}

/**
 * Refuse a sandbox object from the API that breaks the contract: a missing
 * required field the handle reads, or a wrong type, is a `BadRequestError`
 * (400, `BAD_REQUEST`, source `SDK`) naming the field.
 * @internal
 */
export function assertSandboxResponse(sandbox: unknown): asserts sandbox is SandboxDto {
  const checked = checkResponse<SandboxDto>(sandbox, SANDBOX, 'sandbox')
  // An empty or blank id or class is as unusable as a missing one.
  if (isBlank(checked.id)) throw badRequest('sandbox response is missing its id')
  // The id is the path id of every request the handle makes: `.`, `..` or a
  // lone surrogate would resolve to another path (as create and fork
  // responses, and Go, refuse it).
  if (!usablePathId(checked.id)) throw badRequest('sandbox response has an unusable id')
  if (checked.class !== undefined && isBlank(checked.class)) throw badRequest('sandbox response is missing its class')
  // The contract's `minimum: 0` (`int32?` above checks the upper bound).
  if ((checked.ssh_gateway_port ?? 0) < 0) throw badRequest('sandbox response has a negative ssh_gateway_port')
  // The wake fence compares versions, so one past exact integers or below 0 orders nothing.
  if (checked.version !== undefined && checked.version !== null && (!Number.isSafeInteger(checked.version) || checked.version < 0)) {
    throw badRequest('sandbox response has a version that is not a non-negative integer')
  }
  checkDesktopResponse(checked.desktop)
}

export function metadataFromSandbox(sandbox: SandboxDto): SandboxMetadata {
  const development = sandbox.mac_development
  return {
    name: sandbox.name,
    image: artifactRefOf(sandbox.image),
    snapshot: artifactRefOf(sandbox.snapshot),
    labels: parseLabels(sandbox.labels),
    cpu: sandbox.cpu,
    cpuMax: sandbox.cores_max ?? undefined,
    memory: mibToGib(sandbox.memory_mib),
    memoryMax: mibToGib(sandbox.memory_max_mib),
    disk: mibToGib(sandbox.disk_mib),
    diskMax: mibToGib(sandbox.disk_max_mib),
    rawState: sandbox.status ?? undefined,
    state: sandboxState(sandbox.status),
    error: sandbox.error ?? undefined,
    macBootMode: sandbox.mac_boot_mode ?? undefined,
    macDevelopment: development === undefined ? undefined : Object.freeze({
      pauseLimitSeconds: development.pause_limit_seconds,
      pauseDeadlineAt: development.pause_deadline_at ?? undefined,
      runnerBuild: development.runner_build ?? undefined,
      baseDigest: development.base_digest ?? undefined,
      bootStep: development.boot_step ?? undefined,
      bootOutcome: development.boot_outcome ?? undefined,
    }),
    imageBuildId: sandbox.image_build_id ?? undefined,
    // Every API sandbox object carries `class` (checked at the boundary with
    // assertSandboxResponse); partial internal data leaves it unknown.
    sandboxClass: sandboxClass(sandbox.class ?? undefined),
    rawSandboxClass: sandbox.class ?? undefined,
    region: region(sandbox.id, sandbox.region_id),
    persistent: sandbox.persistent ?? undefined,
    kvm: sandbox.kvm ?? undefined,
    desktop: parseDesktop(sandbox.desktop),
    user: sandbox.user ?? undefined,
    spot: sandbox.spot ?? undefined,
    spotEvictedAt: sandbox.spot_evicted_at ?? undefined,
    gpuCount: sandbox.gpu_count ?? undefined,
    // An empty type names no type: absent, as an omitted one.
    gpuType: sandbox.gpu_type || undefined,
    lifecyclePolicy: sandbox.lifecycle_policy ? Object.freeze(parseSandboxLifecycle(sandbox.lifecycle_policy)) : undefined,
    forkedFrom: sandbox.forked_from ?? undefined,
    reservationId: sandbox.reservation_id ?? undefined,
    createdAt: sandbox.created_at ?? undefined,
    updatedAt: sandbox.updated_at ?? undefined,
    startedAt: sandbox.started_at ?? undefined,
    stoppedAt: sandbox.stopped_at ?? undefined,
    // A blank host is no host, as an absent one; port 0 is no port, as the
    // CLI reads it.
    sshGatewayHost: isBlank(sandbox.ssh_gateway_host ?? '') ? undefined : sandbox.ssh_gateway_host ?? undefined,
    sshGatewayPort: (sandbox.ssh_gateway_port ?? 0) > 0 ? sandbox.ssh_gateway_port ?? undefined : undefined,
    // A started sandbox has no start pending, whatever the object says.
    startPending: sandboxState(sandbox.status) === 'started' ? false : sandbox.start_pending ?? undefined,
    lastError: sandbox.last_error ?? undefined,
    // A start no longer pending, or a started sandbox, has no deadline left,
    // whatever the object carries.
    startTimeoutAt: sandbox.start_pending === false || sandboxState(sandbox.status) === 'started' ? undefined : sandbox.start_timeout_at ?? undefined,
    version: sandbox.version ?? undefined,
    // Omitted when empty; a batch-wait item that omits it keeps the handle's.
    caCertificateFingerprints: sandbox.ca_certificate_fingerprints == null ? undefined : Object.freeze([...sandbox.ca_certificate_fingerprints]),
  }
}

export function metadataFromInfo(info: SandboxInfo): SandboxMetadata {
  return {
    name: info.name,
    image: infoArtifact(info.image),
    snapshot: infoArtifact(info.snapshot),
    // Undefined until the API reports them (a create or fork handle).
    labels: info.labels === undefined ? undefined : parseLabels(info.labels),
    cpu: info.cpu,
    cpuMax: info.cpuMax,
    memory: info.memory,
    memoryMax: info.memoryMax,
    disk: info.disk,
    diskMax: info.diskMax,
    state: info.state,
    rawState: info.rawState,
    error: info.error,
    macBootMode: undefined,
    macDevelopment: undefined,
    imageBuildId: info.imageBuildId,
    sandboxClass: sandboxClass(info.rawSandboxClass ?? info.sandboxClass),
    rawSandboxClass: info.rawSandboxClass ?? info.sandboxClass,
    region: region(info.sandboxId, info.region),
    persistent: info.persistent,
    kvm: info.kvm,
    desktop: info.desktop === undefined ? undefined : Object.freeze({ ...info.desktop, resolution: Object.freeze({ ...info.desktop.resolution }) }),
    user: info.user,
    spot: info.spot,
    spotEvictedAt: info.spotEvictedAt,
    gpuCount: info.gpuCount,
    gpuType: info.gpuType,
    lifecyclePolicy: info.lifecyclePolicy ? Object.freeze({ ...info.lifecyclePolicy }) : undefined,
    forkedFrom: info.forkedFrom,
    reservationId: info.reservationId,
    createdAt: info.createdAt,
    updatedAt: info.updatedAt,
    startedAt: info.startedAt,
    stoppedAt: info.stoppedAt,
    // Create and fork handles carry no gateway until a read reports it.
    sshGatewayHost: undefined,
    sshGatewayPort: undefined,
    startPending: undefined,
    lastError: undefined,
    startTimeoutAt: undefined,
    version: undefined,
    caCertificateFingerprints: undefined,
  }
}

function infoArtifact(value: ImageRef | undefined): ImageRef | undefined {
  // Internal fixtures may still carry the historical string form; it is not
  // enough information to identify an artifact and never becomes a reference.
  if (value === undefined || typeof value === 'string') return undefined
  return artifactRefOf(value)
}

function knownFields<T extends object>(value: T): T {
  const output = { ...value }
  for (const [key, field] of Object.entries(output)) {
    if (field === undefined || field === null) Reflect.deleteProperty(output, key)
  }
  return output
}

function lifecycleJSON(policy: SandboxLifecycle | undefined): SandboxLifecycle | undefined {
  if (policy === undefined) return undefined
  return knownFields({
    wakeOnRequest: policy.wakeOnRequest,
    timeoutSeconds: policy.timeoutSeconds,
    onTimeout: policy.onTimeout,
    // Timestamps are the server's strings, verbatim, as Python writes them.
    timeoutAt: policy.timeoutAt,
    idleExpirySeconds: policy.idleExpirySeconds,
    onIdleTimeout: policy.onIdleTimeout,
    idleTimeoutAt: policy.idleTimeoutAt,
    lastActivityAt: policy.lastActivityAt,
    lastActivitySource: policy.lastActivitySource,
  })
}

export function sandboxHandleJSON(id: string, data: SandboxMetadata): SandboxHandleJSON {
  return knownFields({
    sandboxId: id,
    name: data.name,
    state: data.state !== 'unknown' || data.rawState ? data.state : undefined,
    rawState: data.rawState || undefined,
    image: data.image ? knownFields({ id: data.image.id, name: data.image.name }) : undefined,
    snapshot: data.snapshot ? knownFields({ id: data.snapshot.id, name: data.snapshot.name }) : undefined,
    region: data.region,
    labels: data.labels === undefined ? undefined : { ...data.labels },
    cpu: data.cpu,
    cpuMax: data.cpuMax,
    memory: data.memory,
    memoryMax: data.memoryMax,
    disk: data.disk,
    diskMax: data.diskMax,
    memoryMib: observedMib(data.memory),
    memoryMaxMib: observedMib(data.memoryMax),
    diskMib: observedMib(data.disk),
    diskMaxMib: observedMib(data.diskMax),
    sandboxClass: data.sandboxClass,
    rawSandboxClass: data.rawSandboxClass,
    persistent: data.persistent,
    kvm: data.kvm,
    desktop: data.desktop === undefined ? undefined : { ...data.desktop, resolution: { ...data.desktop.resolution } },
    spot: data.spot,
    spotEvictedAt: data.spotEvictedAt,
    gpuCount: data.gpuCount,
    gpuType: data.gpuType,
    lifecyclePolicy: lifecycleJSON(data.lifecyclePolicy),
    forkedFrom: data.forkedFrom,
    reservationId: data.reservationId,
    user: data.user,
    error: data.error,
    imageBuildId: data.imageBuildId,
    createdAt: data.createdAt,
    updatedAt: data.updatedAt,
    startedAt: data.startedAt,
    stoppedAt: data.stoppedAt,
  })
}
