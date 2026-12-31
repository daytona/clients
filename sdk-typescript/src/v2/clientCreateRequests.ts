/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type * as api from './gen/api-types.js'
import type { CreateGpuSandboxOptions, CreateMacosSandboxOptions, CreateSandboxFromSnapshotOptions, CreateSandboxOptions, CreateWindowsSandboxOptions, Resources } from './types.js'
import { assertLifecycleClassSupport, lifecycleBody } from './http.js'
import { assertKnownOptions, badRequest } from './options.js'
import { hasLoneSurrogate, isBlank } from './pyText.js'
import { assertCreateNestedOptions, createEnv, withoutNullOptions, CREATE_KEYS, SNAPSHOT_CREATE_KEYS, MACOS_CREATE_KEYS, GPU_CREATE_KEYS, WINDOWS_CREATE_KEYS } from './clientOptionKeys.js'
import { createRegion, rejectV0Target, createWaitSeconds, wireWaitSeconds, createTimeoutSeconds, imageSourceString, linuxCreateArguments, macosCores, resolveIdempotencyKey, snapshotSourceString } from './clientCreateOptions.js'
import { deprecatedResourcesInput, resourceMib, warnResourcesDeprecated } from './resourceSizing.js'
import { labelsWithName } from './clientCreateNames.js'
import { createNetworkPolicyCreateField } from './NetworkPolicy.js'
import { serializeSandboxSecretsInput } from './SandboxSecrets.js'
import { desktopBody, macosDesktopBody } from './desktop.js'
import type { DesktopBody } from './desktop.js'

// `image` is optional: an imageless Linux create boots the platform default.
type LinuxCreateRequest = Omit<api.CreateSandboxRequest, 'image' | 'desktop'> & {
  readonly image?: string
  readonly desktop?: DesktopBody
  readonly network_policy?: Record<string, unknown> | null
}

/** @internal */
export interface PreparedSandboxCreate {
  readonly path: string
  readonly body: {
    readonly name?: string | null
    readonly wait_seconds?: number | null
    readonly region_id?: string | null
    // The caller's key; submission sends it (or a generated one) as the
    // `Idempotency-Key` header and drops it from the body.
    readonly idempotency_key?: string | null
  }
  readonly metadata: {
    readonly autoDelete: boolean
    /** The caller's wait, uncapped (the body carries it capped). */
    readonly waitSeconds: number
    readonly image?: string
    readonly snapshot?: string
    /**
     * The class the create route fixes; absent for a GPU create, whose class
     * can depend on the type the API picked (a GB10 sandbox is expected to
     * report linux).
     */
    readonly sandboxClass?: 'linux' | 'macos' | 'windows'
    /** Unknown for a snapshot restore, which inherits it from the snapshot. */
    readonly persistent?: boolean
    /** The requested `kvm`; the create response has no such field. */
    readonly kvm?: boolean
    /** Deprecated inputs the create used, sent as `X-Daytona-Deprecated`. */
    readonly deprecated?: string
  }
}

/**
 * @internal `checkedDesktop` is a desktop already read and checked
 * (`createFromBuild` reads it before the build); it replaces `desktop` in the options.
 */
export function linuxCreateRequest(imageOrOptions: string | CreateSandboxOptions | undefined, maybeOptions: CreateSandboxOptions | undefined, checkedDesktop?: DesktopBody): PreparedSandboxCreate {
  const { source, options: given } = linuxCreateArguments(imageOrOptions, maybeOptions)
  rejectV0Target(given)
  assertKnownOptions('CreateSandboxOptions', given, CREATE_KEYS)
  const options = withoutNullOptions(given, CREATE_KEYS, 'Resources')
  // Read once, from the copy above, which read every option once: what is
  // checked is what is sent (`desktopBody` reads `null` as omitted).
  const desktop = checkedDesktop ?? desktopBody(options.desktop)
  assertCreateNestedOptions(options)
  assertCores(options.resources)
  const route = 'linux'
  const lifecyclePolicy = lifecycleBody(options.lifecyclePolicy, { creating: true }) as api.CreateSandboxRequest['lifecycle_policy']
  assertLifecycleClassSupport(options.lifecyclePolicy ?? undefined, { sandboxClass: route, persistent: options.persistent === true })
  const body: LinuxCreateRequest = {
    name: options.name,
    ...(source !== undefined ? { image: source } : {}),
    env: createEnv(options.env),
    desktop,
    region_id: createRegion(options),
    ...sizing(options.resources),
    ports: options.ports?.map((port) => ({ port: port.port, proto: port.proto ?? 'tcp' })),
    volumes: options.volumes?.map((volume) => ({ volume: volume.volumeId, mount_path: volume.mountPath, subpath: volume.subpath, read_only: volume.readOnly === true ? true : undefined })),
    secrets: options.secrets === undefined ? undefined : serializeSandboxSecretsInput(options.secrets, { creating: true }).secrets,
    labels: labelsWithName(options.name, options.labels),
    spot: options.spot,
    persistent: options.persistent,
    kvm: options.kvm,
    lifecycle_policy: lifecyclePolicy,
    network_policy: createNetworkPolicyCreateField(options),
    cpu_arch: options.cpuArch,
    cpu_type: options.cpuType,
    user: options.user,
    wait_seconds: wireWaitSeconds(createWaitSeconds(options.waitSeconds)),
    create_timeout_seconds: createTimeoutSeconds(options.createTimeoutSeconds),
    idempotency_key: resolveIdempotencyKey(options.idempotencyKey),
  }
  return { path: '/sandboxes', body, metadata: { autoDelete: options.autoDelete ?? false, waitSeconds: createWaitSeconds(options.waitSeconds), image: source, sandboxClass: route, persistent: options.persistent, kvm: options.kvm, ...deprecatedResourcesInput(options.resources) } }
}

/** @internal */
export function snapshotCreateRequest(snapshot: string, options: CreateSandboxFromSnapshotOptions): PreparedSandboxCreate {
  rejectV0Target(options)
  assertKnownOptions('CreateSandboxFromSnapshotOptions', options, SNAPSHOT_CREATE_KEYS)
  options = withoutNullOptions(options, SNAPSHOT_CREATE_KEYS)
  assertCreateNestedOptions(options)
  const source = snapshotSourceString(snapshot)
  const lifecyclePolicy = lifecycleBody(options.lifecyclePolicy, { creating: true }) as api.CreateSandboxFromSnapshotRequest['lifecycle_policy']
  // Persistence belongs to the snapshot; only the API can validate its actions.
  const body: api.CreateSandboxFromSnapshotRequest = {
    name: options.name,
    snapshot: source,
    labels: labelsWithName(options.name, options.labels),
    lifecycle_policy: lifecyclePolicy,
    ports: options.ports?.map((port) => ({ port: port.port, proto: port.proto ?? 'tcp' })),
    region_id: createRegion(options),
    wait_seconds: wireWaitSeconds(createWaitSeconds(options.waitSeconds)),
    create_timeout_seconds: createTimeoutSeconds(options.createTimeoutSeconds),
    idempotency_key: resolveIdempotencyKey(options.idempotencyKey),
  }
  return { path: '/sandboxes/from-snapshot', body, metadata: { autoDelete: options.autoDelete ?? false, waitSeconds: createWaitSeconds(options.waitSeconds), snapshot: source, sandboxClass: 'linux' } }
}

/** @internal */
export function macosCreateRequest(image: string, options: CreateMacosSandboxOptions): PreparedSandboxCreate {
  rejectV0Target(options)
  assertKnownOptions('CreateMacosSandboxOptions', options, MACOS_CREATE_KEYS)
  options = withoutNullOptions(options, MACOS_CREATE_KEYS, 'MacosResources')
  assertCreateNestedOptions(options)
  const source = imageSourceString(image, 'createMacos')
  if (options.autoRenew !== undefined && options.reservation !== 'new') {
    throw badRequest('macos create takes autoRenew only with reservation: "new"')
  }
  if (options.model !== undefined && options.reservation !== 'new') {
    throw badRequest('macos create takes model only with reservation: "new"')
  }
  // A blank model is refused before the request, as the API refuses it as not
  // a Mac model ID: to buy the cheapest model that fits, the caller omits
  // `model`. (A non-string is refused by the type checks.)
  if (typeof options.model === 'string' && isBlank(options.model)) throw badRequest('model must not be blank')
  const cores = macosCores(options.resources?.cpu)
  warnResourcesDeprecated(options.resources, true)
  const memoryMib = resourceMib(options.resources, 'memory', 4096)
  const diskMib = resourceMib(options.resources, 'disk', 81920)
  // SAFETY: lifecycleBody validates and serializes the shared lifecycle fields.
  const lifecyclePolicy = lifecycleBody(options.lifecyclePolicy, { creating: true }) as api.CreateMacosSandboxRequest['lifecycle_policy']
  assertLifecycleClassSupport(options.lifecyclePolicy ?? undefined, { sandboxClass: 'macos', persistent: options.persistent === true })
  const body: api.CreateMacosSandboxRequest = {
    name: options.name,
    image: source,
    env: createEnv(options.env),
    secrets: options.secrets === undefined ? undefined : serializeSandboxSecretsInput(options.secrets, { creating: true }).secrets,
    region_id: createRegion(options),
    ports: options.ports?.map((port) => ({ port: port.port, proto: port.proto ?? 'tcp' })),
    labels: labelsWithName(options.name, options.labels),
    persistent: options.persistent,
    volumes: options.volumes?.map((volume) => ({ volume: volume.volumeId, mount_path: volume.mountPath, subpath: volume.subpath, read_only: volume.readOnly === true ? true : undefined })),
    cores,
    memory_mib: memoryMib,
    disk_mib: diskMib,
    reservation: options.reservation,
    auto_renew: options.autoRenew,
    model: options.model,
    ca_certificates: caCertificates(options.caCertificates),
    desktop: macosDesktopBody(options.desktop),
    lifecycle_policy: lifecyclePolicy,
    wait_seconds: wireWaitSeconds(createWaitSeconds(options.waitSeconds)),
    create_timeout_seconds: createTimeoutSeconds(options.createTimeoutSeconds),
    idempotency_key: resolveIdempotencyKey(options.idempotencyKey),
    // The helper checks property presence and validates before serializing.
    network_policy: createNetworkPolicyCreateField(options),
  }
  return { path: '/sandboxes/macos', body, metadata: { autoDelete: options.autoDelete ?? false, waitSeconds: createWaitSeconds(options.waitSeconds), image: source, sandboxClass: 'macos', persistent: options.persistent, ...deprecatedResourcesInput(options.resources) } }
}

// The contract bounds the list (at most 4) and each certificate (at most 16384
// characters); the API parses and checks the PEM itself.
function caCertificates(value: readonly string[] | undefined): string[] | undefined {
  if (value === undefined) return undefined
  if (!Array.isArray(value)) throw badRequest('caCertificates must be an array of PEM strings')
  // Every index, holes of a sparse array included (`some` skips them).
  const certificates: string[] = Array.from(value)
  if (certificates.some((item: unknown) => typeof item !== 'string')) throw badRequest('caCertificates must be an array of PEM strings')
  if (certificates.length > 4) throw badRequest('caCertificates takes at most 4 certificates')
  // Characters are code points, as the contract's maxLength counts them.
  if (certificates.some((item) => [...item].length > 16384)) throw badRequest('each of caCertificates must be at most 16384 characters')
  return certificates
}

/** The CPU checks `create`, `createWindows` and `createGpu` share. */
function assertCores(resources: Resources | undefined): void {
  for (const axis of ['cpu', 'cpuMax'] as const) {
    const cores: unknown = resources?.[axis]
    if (cores !== undefined && (typeof cores !== 'number' || !Number.isFinite(cores) || cores <= 0)) {
      throw badRequest(`resources.${axis} must be a positive number of cores`)
    }
    // The contract's cores_max is a positive multiple of 0.5.
    if (axis === 'cpuMax' && cores !== undefined && !Number.isInteger((cores as number) * 2)) {
      throw badRequest('resources.cpuMax must be a positive multiple of 0.5 cores')
    }
  }
}

/** The sizing fields `create`, `createWindows` and `createGpu` share. */
function sizing(resources: Resources | undefined): Pick<api.CreateSandboxRequest, 'cpu' | 'cores_max' | 'memory_mib' | 'memory_max_mib' | 'disk_mib' | 'disk_max_mib'> {
  warnResourcesDeprecated(resources)
  return {
    cpu: resources?.cpu,
    cores_max: resources?.cpuMax,
    memory_mib: resourceMib(resources, 'memory'),
    memory_max_mib: resourceMib(resources, 'memoryMax'),
    disk_mib: resourceMib(resources, 'disk'),
    disk_max_mib: resourceMib(resources, 'diskMax'),
  }
}

/** @internal */
export function windowsCreateRequest(image: string, options: CreateWindowsSandboxOptions): PreparedSandboxCreate {
  rejectV0Target(options)
  assertKnownOptions('CreateWindowsSandboxOptions', options, WINDOWS_CREATE_KEYS)
  options = withoutNullOptions(options, WINDOWS_CREATE_KEYS, 'Resources')
  assertCreateNestedOptions(options)
  const source = imageSourceString(image, 'createWindows')
  assertCores(options.resources)
  // SAFETY: lifecycleBody validates and serializes the shared lifecycle fields.
  const lifecyclePolicy = lifecycleBody(options.lifecyclePolicy, { creating: true }) as api.CreateWindowsSandboxRequest['lifecycle_policy']
  assertLifecycleClassSupport(options.lifecyclePolicy ?? undefined, { sandboxClass: 'windows', persistent: options.persistent === true })
  const body: Omit<api.CreateWindowsSandboxRequest, 'network_policy'> & { readonly network_policy?: Record<string, unknown> | null } = {
    name: options.name,
    image: source,
    env: createEnv(options.env),
    region_id: createRegion(options),
    ...sizing(options.resources),
    ports: options.ports?.map((port) => ({ port: port.port, proto: port.proto ?? 'tcp' })),
    secrets: options.secrets === undefined ? undefined : serializeSandboxSecretsInput(options.secrets, { creating: true }).secrets,
    labels: labelsWithName(options.name, options.labels),
    persistent: options.persistent,
    spot: options.spot,
    lifecycle_policy: lifecyclePolicy,
    network_policy: createNetworkPolicyCreateField(options),
    wait_seconds: wireWaitSeconds(createWaitSeconds(options.waitSeconds)),
    create_timeout_seconds: createTimeoutSeconds(options.createTimeoutSeconds),
    idempotency_key: resolveIdempotencyKey(options.idempotencyKey),
  }
  return { path: '/sandboxes/windows', body, metadata: { autoDelete: options.autoDelete ?? false, waitSeconds: createWaitSeconds(options.waitSeconds), image: source, sandboxClass: 'windows', persistent: options.persistent, ...deprecatedResourcesInput(options.resources) } }
}

/**
 * The contract's `GpuTypeSelector`: one type name, or several in preference
 * order. Open: any string is sent unchanged and the API checks it.
 */
function gpuTypeWire(value: unknown): string | string[] | undefined {
  if (value === undefined) return undefined
  const names = typeof value === 'string' ? [value] : value
  if (!Array.isArray(names) || !names.every((item): item is string => typeof item === 'string')) {
    throw badRequest('gpuType must be a string or a list of strings')
  }
  // A lone surrogate has no UTF-8 form, as for every other text input.
  if (names.some(hasLoneSurrogate)) throw badRequest('gpuType entries must not contain a lone surrogate')
  return typeof value === 'string' ? value : [...names]
}

/** @internal */
export function gpuCreateRequest(image: string, options: CreateGpuSandboxOptions): PreparedSandboxCreate {
  rejectV0Target(options)
  assertKnownOptions('CreateGpuSandboxOptions', options, GPU_CREATE_KEYS)
  options = withoutNullOptions(options, GPU_CREATE_KEYS, 'Resources')
  assertCreateNestedOptions(options)
  const source = imageSourceString(image, 'createGpu')
  // Only the count's type is checked; the API owns its range.
  const gpuCount: unknown = options.gpuCount === undefined ? 1 : options.gpuCount
  if (typeof gpuCount !== 'number' || !Number.isInteger(gpuCount)) throw badRequest('gpuCount must be an integer')
  const gpuType = gpuTypeWire(options.gpuType)
  assertCores(options.resources)
  // SAFETY: lifecycleBody validates and serializes the shared lifecycle fields.
  const lifecyclePolicy = lifecycleBody(options.lifecyclePolicy, { creating: true }) as api.CreateGpuSandboxRequest['lifecycle_policy']
  assertLifecycleClassSupport(options.lifecyclePolicy ?? undefined, { sandboxClass: 'gpu', persistent: false })
  const body: Omit<api.CreateGpuSandboxRequest, 'network_policy'> & { readonly network_policy?: Record<string, unknown> | null } = {
    name: options.name,
    image: source,
    gpu: gpuCount,
    gpu_type: gpuType,
    env: createEnv(options.env),
    region_id: createRegion(options),
    ...sizing(options.resources),
    ports: options.ports?.map((port) => ({ port: port.port, proto: port.proto ?? 'tcp' })),
    volumes: options.volumes?.map((volume) => ({ volume: volume.volumeId, mount_path: volume.mountPath, subpath: volume.subpath, read_only: volume.readOnly === true ? true : undefined })),
    secrets: options.secrets === undefined ? undefined : serializeSandboxSecretsInput(options.secrets, { creating: true }).secrets,
    labels: labelsWithName(options.name, options.labels),
    lifecycle_policy: lifecyclePolicy,
    network_policy: createNetworkPolicyCreateField(options),
    user: options.user,
    wait_seconds: wireWaitSeconds(createWaitSeconds(options.waitSeconds)),
    create_timeout_seconds: createTimeoutSeconds(options.createTimeoutSeconds),
    idempotency_key: resolveIdempotencyKey(options.idempotencyKey),
  }
  // No class: it can depend on the type the API picked, so the handle reads
  // it. A GPU sandbox is never persistent.
  return { path: '/sandboxes/gpu', body, metadata: { autoDelete: options.autoDelete ?? false, waitSeconds: createWaitSeconds(options.waitSeconds), image: source, persistent: false, ...deprecatedResourcesInput(options.resources) } }
}
