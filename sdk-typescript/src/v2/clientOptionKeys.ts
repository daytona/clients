/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { isBlank } from './pyText.js'
import type { DesktopConfig } from './desktop.js'
import { assertKnownOptions, assertLabels, assertOptionsObject, badRequest, envKey, envValue, isPlainStringRecord, optionKeys } from './options.js'
import type { OptionKeys } from './options.js'
import type {
  CreateRequestBaseOptions, CreateSandboxOptions, CreateSandboxFromSnapshotOptions,
  CreateMacosSandboxOptions, CreateWindowsSandboxOptions, CreateGpuSandboxOptions, CreateFromBuildOptions, FindByNameOptions, GetLimitsOptions,
  ListSandboxesOptions, SearchSandboxesOptions, SandboxConnectOptions, Resources,
  MacosResources, PortMapping, VolumeMount, LifecyclePolicyOptions, SandboxSecretAttachment,
} from './types.js'

const BASE_KEYS = optionKeys<CreateRequestBaseOptions>()({
  name: true, labels: true, ports: true, lifecyclePolicy: true, region: true,
  waitSeconds: true, createTimeoutSeconds: true, idempotencyKey: true, autoDelete: true,
})
export const CREATE_KEYS = optionKeys<CreateSandboxOptions>()({
  ...BASE_KEYS, volumes: true, env: true, resources: true, secrets: true, spot: true,
  user: true, networkPolicy: true, cpuArch: true, cpuType: true, persistent: true, desktop: true, kvm: true,
})
export const SNAPSHOT_CREATE_KEYS = optionKeys<CreateSandboxFromSnapshotOptions>()(BASE_KEYS)
export const MACOS_CREATE_KEYS = optionKeys<CreateMacosSandboxOptions>()({
  ...BASE_KEYS, volumes: true, env: true, secrets: true, resources: true, persistent: true,
  reservation: true, autoRenew: true, model: true, caCertificates: true, networkPolicy: true, desktop: true,
})
export const WINDOWS_CREATE_KEYS = optionKeys<CreateWindowsSandboxOptions>()({
  ...BASE_KEYS, env: true, resources: true, secrets: true, spot: true, persistent: true, networkPolicy: true,
})
export const GPU_CREATE_KEYS = optionKeys<CreateGpuSandboxOptions>()({
  ...BASE_KEYS, gpuType: true, gpuCount: true, volumes: true, env: true, resources: true,
  secrets: true, user: true, networkPolicy: true,
})
export const BUILD_CREATE_KEYS = optionKeys<CreateFromBuildOptions>()({
  ...CREATE_KEYS, idleExpirySeconds: true, buildTimeoutSeconds: true,
})
export const FIND_KEYS = optionKeys<FindByNameOptions>()({ region: true })
export const LIMITS_KEYS = optionKeys<GetLimitsOptions>()({ organizationId: true })
export const LIST_KEYS = optionKeys<ListSandboxesOptions>()({ cursor: true, limit: true })
export const SEARCH_KEYS = optionKeys<SearchSandboxesOptions>()({
  q: true, namePrefix: true, idPrefix: true, states: true, sandboxClass: true, region: true,
  imageRef: true, imageRefPrefix: true, labels: true, persistent: true, spot: true, forkedFrom: true,
  minCores: true, maxCores: true, minMemoryMib: true, maxMemoryMib: true,
  minDiskMib: true, maxDiskMib: true, createdStartAt: true, createdEndAt: true,
  updatedStartAt: true, updatedEndAt: true, lastActivityStartAt: true,
  lastActivityEndAt: true, sort: true, order: true, cursor: true, limit: true,
})
export const CONNECT_KEYS = optionKeys<SandboxConnectOptions>()({ toolboxUrl: true, accessToken: true, autoDelete: true })
export const RESOURCES_KEYS = optionKeys<Resources>()({ cpu: true, cpuMax: true, memory: true, memoryMax: true, disk: true, diskMax: true, memoryMib: true, memoryMaxMib: true, diskMib: true, diskMaxMib: true })
export const MACOS_RESOURCES_KEYS = optionKeys<MacosResources>()({ cpu: true, memory: true, disk: true, memoryMib: true, diskMib: true })
const PORT_KEYS = optionKeys<PortMapping>()({ port: true, proto: true })
const VOLUME_KEYS = optionKeys<VolumeMount>()({ volumeId: true, mountPath: true, subpath: true, readOnly: true })
export const LIFECYCLE_POLICY_KEYS = optionKeys<LifecyclePolicyOptions>()({ timeoutSeconds: true, onTimeout: true, idleExpirySeconds: true, onIdleTimeout: true, wakeOnRequest: true })

/**
 * The create and fork options a JavaScript `null` leaves out, exactly where
 * Python's `None` does for that parameter. `waitSeconds` is not here (Python
 * refuses `None`), nor `networkPolicy` (Python's `None` sends an explicit
 * null policy), nor the TypeScript-only `autoDelete` (a boolean).
 * @internal
 */
export const NULL_MEANS_OMITTED: ReadonlySet<string> = new Set([
  'name', 'labels', 'ports', 'lifecyclePolicy', 'region', 'createTimeoutSeconds', 'idempotencyKey',
  'volumes', 'env', 'resources', 'secrets', 'spot', 'user', 'cpuArch', 'cpuType', 'persistent', 'kvm',
  'reservation', 'autoRenew', 'model', 'caCertificates', 'idleExpirySeconds', 'buildTimeoutSeconds', 'memory', 'gpuType',
])

/**
 * A copy of the options with every `null` that Python reads as an omitted
 * `None` left out. Each key `known` lists is read once, through prototypes
 * and getters (a class instance's accessors included), as
 * `snapshotOptions` reads them; the caller has checked the keys. The nested
 * `resources`, `lifecyclePolicy`, `ports` and `volumes` entries are copied
 * the same way, after their own key check, so the request and its checks see
 * one read of each field.
 * @internal
 */
export function withoutNullOptions<T extends object>(options: T, known: OptionKeys<T>, resources?: 'Resources' | 'MacosResources'): T {
  if (typeof options !== 'object' || options === null) return options
  const copy = knownValues(options, Object.keys(known), (key) => NULL_MEANS_OMITTED.has(key))
  // The fields of nested option objects follow the same rule as their Python
  // dataclass fields: every `Resources` / `MacosResources` field and a volume
  // mount's `subpath` / `readOnly` default to `None`. A port entry's `port`
  // and `proto`, and a mount's `volumeId` / `mountPath`, are refused as
  // `None` is; the lifecycle and network policy validators already read null
  // as Python does.
  if (resources !== undefined && copy.resources !== undefined) {
    const keys = resources === 'Resources' ? RESOURCES_KEYS : MACOS_RESOURCES_KEYS
    copy.resources = nestedCopy(resources, copy.resources, keys, () => true)
  }
  // Anything but an options object gets the lifecycle validator's own message.
  const policy = copy.lifecyclePolicy
  if (typeof policy === 'object' && policy !== null && !Array.isArray(policy)) {
    copy.lifecyclePolicy = nestedCopy('LifecyclePolicyOptions', policy, LIFECYCLE_POLICY_KEYS, () => false)
  }
  if (Array.isArray(copy.ports)) {
    copy.ports = copy.ports.map((port: unknown) => nestedCopy('PortMapping', port, PORT_KEYS, () => false))
  }
  if (Array.isArray(copy.volumes)) {
    copy.volumes = copy.volumes.map((volume: unknown) => nestedCopy('VolumeMount', volume, VOLUME_KEYS, (key) => key === 'subpath' || key === 'readOnly'))
  }
  // SAFETY: the known keys and their values, with Python's omitted `None`s left out.
  return copy as T
}

/** A nested options entry, checked as an options object with known keys, then copied by {@link knownValues}. */
function nestedCopy<T>(typeName: string, value: unknown, known: OptionKeys<T>, nullOmitted: (key: string) => boolean): Record<string, unknown> {
  assertOptionsObject(typeName, value)
  assertKnownOptions(typeName, value, known)
  return knownValues(value, Object.keys(known), nullOmitted)
}

/** Each of `keys` read once from `value` (prototypes and getters included); unset and omitted-null values are left out. */
function knownValues<T extends object>(value: T, keys: readonly string[], nullOmitted: (key: string) => boolean): Record<string, unknown> {
  const copy: Record<string, unknown> = {}
  for (const key of keys) {
    const entry: unknown = Reflect.get(value, key)
    if (entry === undefined || (entry === null && nullOmitted(key))) continue
    copy[key] = entry
  }
  return copy
}

/** The create options whose values are checked before any request (shared by every create route). */
interface CreateValueOptions extends CreateRequestBaseOptions {
  readonly desktop?: DesktopConfig
  readonly volumes?: readonly VolumeMount[]
  readonly env?: Readonly<Record<string, string>>
  readonly secrets?: readonly (string | SandboxSecretAttachment)[]
  readonly spot?: boolean
  readonly user?: string
  readonly cpuArch?: string
  readonly cpuType?: string
  readonly persistent?: boolean
  readonly kvm?: boolean
  readonly reservation?: string
  readonly autoRenew?: boolean
  readonly model?: string
}

function optionalTyped(options: CreateValueOptions, key: keyof CreateValueOptions, kind: 'string' | 'boolean'): void {
  const value: unknown = Reflect.get(options, key)
  if (value !== undefined && typeof value !== kind) throw badRequest(`${key} must be a ${kind}`)
}

function arrayOf(value: unknown, message: string): readonly unknown[] | undefined {
  if (value === undefined) return undefined
  if (!Array.isArray(value)) throw badRequest(message)
  return value
}

/**
 * Every create route's option values, checked before any request (and, for
 * createFromBuild, before the build): a mistyped value is refused, never
 * forwarded. Nested entries must be options objects with known keys.
 */
export function assertCreateNestedOptions(options: CreateValueOptions): void {
  // `null` means no policy, and a non-object value gets the lifecycle
  // validator's own message; only an options object has keys to check.
  const policy = options.lifecyclePolicy
  if (policy !== null && typeof policy === 'object' && !Array.isArray(policy)) assertKnownOptions('LifecyclePolicyOptions', policy, LIFECYCLE_POLICY_KEYS)
  for (const port of arrayOf(options.ports, 'ports must be an array of { port } objects') ?? []) {
    assertOptionsObject('PortMapping', port)
    assertKnownOptions('PortMapping', port, PORT_KEYS)
    const { port: number, proto } = port as PortMapping
    if (typeof number !== 'number' || !Number.isInteger(number) || number < 1 || number > 65535) throw badRequest('ports[].port must be an integer in 1..65535')
    // The contract's PortProtocol values only: SDK inputs are closed.
    if (proto !== undefined && proto !== 'tcp' && proto !== 'udp') throw badRequest("ports[].proto must be 'tcp' or 'udp'")
  }
  for (const volume of arrayOf(options.volumes, 'volumes must be an array of { volumeId, mountPath } objects') ?? []) {
    assertOptionsObject('VolumeMount', volume)
    assertKnownOptions('VolumeMount', volume, VOLUME_KEYS)
    const { volumeId, mountPath, subpath, readOnly } = volume as VolumeMount
    // Python's whitespace set, as Python's `str.strip()` tests blankness.
    if (typeof volumeId !== 'string' || isBlank(volumeId)) throw badRequest('volumes[].volumeId must be a non-empty string')
    if (typeof mountPath !== 'string' || isBlank(mountPath)) throw badRequest('volumes[].mountPath must be a non-empty string')
    if (subpath !== undefined && typeof subpath !== 'string') throw badRequest('volumes[].subpath must be a string')
    if (readOnly !== undefined && typeof readOnly !== 'boolean') throw badRequest('volumes[].readOnly must be a boolean')
  }
  if (options.env !== undefined) {
    if (!isPlainStringRecord(options.env)) throw badRequest('env must be a plain object of string to string')
    // The names and values `updateEnv` takes. The request builders send a
    // copy (`createEnv`), so a later change to the caller's object is not sent.
    for (const [key, value] of Object.entries(options.env)) {
      envKey(key)
      envValue(value)
    }
  }
  if (options.labels !== undefined) assertLabels(options.labels)
  if (options.name !== undefined && typeof options.name !== 'string') throw badRequest('name must be a string')
  for (const key of ['user', 'cpuArch', 'cpuType', 'reservation', 'model'] as const) optionalTyped(options, key, 'string')
  for (const key of ['spot', 'persistent', 'kvm', 'autoRenew', 'autoDelete'] as const) optionalTyped(options, key, 'boolean')
  // The platform's architectures (the contract's CpuArchitecture), as for the image option: SDK inputs are closed.
  if (options.cpuArch !== undefined && options.cpuArch !== 'amd64' && options.cpuArch !== 'arm64') throw badRequest('cpuArch must be "amd64" or "arm64"')
}

/**
 * A copy of a create's `env`, checked by {@link assertCreateNestedOptions}:
 * the request carries it, never the caller's object.
 * @internal
 */
export function createEnv(env: Readonly<Record<string, string>> | undefined): Record<string, string> | undefined {
  return env === undefined ? undefined : { ...env }
}
