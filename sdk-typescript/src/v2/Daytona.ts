/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { pathSegment } from './pathSegment.js'
import type { AxiosInstance } from 'axios'
import { createHttpClient, HttpTransport } from './http.js'
import type { HttpClientOptions } from './http.js'
import { assertKnownOptions, badRequest, snapshotOptions } from './options.js'
import { concealFields, credentialSafeDiagnostics } from '../diagnostics.js'
import { INTERNAL } from './internal.js'
import { BadRequestError, ClientClosedError } from './errors/DaytonaError.js'
import type { ImageBuilder } from './Image.js'
import { Sandbox } from './Sandbox.js'
import type { SandboxConnectOptionsFromCreate } from './Sandbox.js'
import { ImagesService } from './Images.js'
import { SecretsService } from './Secret.js'
import { RegistriesService } from './Registries.js'
import { ReservationsService } from './Reservations.js'
import { MacModelsService } from './MacModels.js'
import { SnapshotsService } from './Snapshots.js'
import { VolumesService } from './Volume.js'
import { auditActionList, projectApiKey, projectBudget, organizationLimits } from './accountMappers.js'
import { LIMITS_KEYS, LIST_KEYS } from './clientOptionKeys.js'
import { clientConnectionConfig } from './clientConfig.js'
import { buildSandboxImage, createSandbox } from './clientCreate.js'
import { linuxCreateRequest, snapshotCreateRequest, macosCreateRequest, windowsCreateRequest, gpuCreateRequest } from './clientCreateRequests.js'
import { getSandbox, listSandboxes, searchSandboxes, searchSandboxesIter, findSandboxesByName } from './clientSandboxes.js'
import { SearchProbe } from './searchFirst.js'
import type { SandboxClientContext } from './clientSandboxes.js'
import type * as api from './gen/api-types.js'
import { attachHub, detachHub, eventsHubConfig } from './events.js'
import type { EventsHubConfig, WaitHub } from './events.js'
import type { AuditActionList, ProjectApiKey, CreateFromBuildOptions, FindByNameOptions, LifecycleWaitOptions, WakeOptions, CreateMacosSandboxOptions, CreateWindowsSandboxOptions, CreateGpuSandboxOptions, GpuType, CreateSandboxFromSnapshotOptions, CreateSandboxOptions, DaytonaConfig, GetLimitsOptions, ListResult, ListSandboxesOptions, OrganizationLimits, ProjectBudget, SandboxConnectOptions, SandboxInfo, SearchResult, SearchSandboxesOptions, SandboxDto } from './types.js'
import { isBlank } from './pyText.js'
import { iterPages } from './pages.js'

export { DEFAULT_V2_API_URL } from './clientConfig.js'

export class Daytona {
  public readonly images: ImagesService
  public readonly snapshots: SnapshotsService
  public readonly volumes: VolumesService
  public readonly secrets: SecretsService
  /** Container-registry credentials (write-only passwords). */
  public readonly registries: RegistriesService
  public readonly reservations: ReservationsService
  /** The Mac model registry that `reservations.create({ model })` draws from. */
  public readonly macModels: MacModelsService
  private readonly api: AxiosInstance
  private readonly apiTransport: HttpTransport
  private readonly apiKey?: string
  private keyOrganization?: Promise<string>
  private readonly apiUrl: string
  private readonly httpOptions: HttpClientOptions
  private readonly maxResponseBytes: number
  private readonly hubShared: boolean
  private readonly hubEventsConfig: EventsHubConfig
  private readonly hubIdentityKey: string
  private hub: WaitHub | undefined
  private readonly hubApi: AxiosInstance
  private closed = false
  // Aborted by close(): a wait pausing to retry a failed read ends at once.
  private readonly closing = new AbortController()
  // Remembers a deployment that does not serve sandbox search (list()).
  private readonly sandboxSearchProbe = new SearchProbe()

  constructor(config: DaytonaConfig = {}) {
    const connection = clientConnectionConfig(config)
    this.apiKey = connection.apiKey
    this.apiUrl = connection.apiUrl
    this.hubIdentityKey = connection.hubIdentityKey
    this.httpOptions = { ...connection.httpOptions, closed: this.closing.signal, ensureOpen: () => {
      if (this.closed) throw new ClientClosedError()
    } }
    this.maxResponseBytes = connection.maxResponseBytes
    this.apiTransport = new HttpTransport(this.apiUrl, this.apiKey, connection.requestTimeoutMs, this.httpOptions)
    this.api = createHttpClient(this.apiUrl, this.apiKey, connection.requestTimeoutMs, this.httpOptions)
    // A shared events hub outlives the client that created it: its instance has
    // no closed-client check, so closing this client never breaks the waits of
    // another client attached to the same hub (each wait checks its own client).
    this.hubApi = createHttpClient(this.apiUrl, this.apiKey, connection.requestTimeoutMs, connection.httpOptions)
    this.images = new ImagesService(INTERNAL, this.api, this.apiTransport)
    this.snapshots = new SnapshotsService(INTERNAL, this.api)
    this.volumes = new VolumesService(INTERNAL, this.api)
    this.secrets = new SecretsService(INTERNAL, this.api)
    this.registries = new RegistriesService(INTERNAL, this.api)
    this.reservations = new ReservationsService(INTERNAL, this.api)
    this.macModels = new MacModelsService(INTERNAL, this.api)
    this.hubShared = connection.sharedHub
    this.hubEventsConfig = eventsHubConfig(connection.events)
    // The hub identity is the API key itself for key auth.
    concealFields(this, ['apiKey', 'hubIdentityKey'])
    credentialSafeDiagnostics(this, () => ({ type: 'DaytonaV2' }))
  }

  // None once closed: a handle built from a completed response (a create that
  // finished during close()) is still returned; its requests then throw
  // ClientClosedError.
  private acquireHub(): WaitHub | undefined {
    if (this.closed) return undefined
    if (this.hub?.closed) this.hub = undefined
    if (this.hub === undefined) {
      this.hub = attachHub({
        apiUrl: this.apiUrl,
        apiKey: this.hubIdentityKey,
        // v2 has no client-level target (region is per create): not a key part.
        target: undefined,
        shared: this.hubShared,
        config: this.hubEventsConfig,
        // The client's own instance: its maxResponseBytes caps the hub's
        // ticket mint and long-poll fallback (neither is a file transfer).
        _api: this.hubApi,
        maxResponseBytes: this.maxResponseBytes,
      })
    }
    return this.hub
  }

  /** Close this client. New requests on stored clients and their handles throw
   * `ClientClosedError`; closing the root lets `root.v2` build a fresh client. */
  public async close(): Promise<void> {
    this.closed = true
    this.closing.abort()
    const hub = this.hub
    if (hub !== undefined) {
      this.hub = undefined
      await detachHub(hub, {
        apiUrl: this.apiUrl,
        apiKey: this.hubIdentityKey,
        // v2 has no client-level target (region is per create): not a key part.
        target: undefined,
        shared: this.hubShared,
      })
    }
  }

  /** Return the actions the audit log can record for each target type. */
  public async listAuditActions(): Promise<AuditActionList> {
    return this.api.get<api.AuditActionList>('/audit/actions').then((response) => auditActionList(response.data))
  }

  /**
   * Describe the API key this client authenticates with: its name, masked
   * display parts, the project and organization it acts in, its permissions,
   * expiry and last use. The token itself is never returned.
   */
  public async currentApiKey(): Promise<ProjectApiKey> {
    return this.api.get<api.ProjectApiKeyWithContext>('/api-keys/current').then((response) => projectApiKey(response.data))
  }

  /**
   * Return the monthly spend budget of the API key's project. An unset budget
   * has undefined limit and period fields. The key needs `read:spending`.
   * Spend is calculated at list price, before credits, and lags usage by
   * several minutes. While the project is over its budget, creating,
   * starting, resuming, restarting or forking a sandbox in it, reserving or
   * renewing a Mac, or starting a Dockerfile image build throws
   * `ProjectBudgetExceededError`.
   */
  public async getProjectBudget(): Promise<ProjectBudget> {
    return this.api.get<api.ProjectBudget>('/usage/budget').then((response) => projectBudget(response.data))
  }

  /**
   * Return the organization's limits and current usage. An undefined `limit` means
   * unlimited, except on the deprecated sandbox and storage counts, whose limit is
   * not returned. With an API key the organization defaults to the key's own,
   * looked up once and cached; with `jwtToken` authentication pass
   * `organizationId`. The credential needs `read:limits`. Member counts
   * (`members`) are not included: they are served to signed-in members only.
   */
  public async getLimits(options: GetLimitsOptions = {}): Promise<OrganizationLimits> {
    assertKnownOptions('GetLimitsOptions', options, LIMITS_KEYS)
    const organizationId = options.organizationId ?? await this.keyOrganizationId()
    return this.api
      .get<api.OrganizationLimits>(`/orgs/${pathSegment(organizationId, 'organizationId')}/limits`)
      .then((response) => organizationLimits(response.data))
  }

  // One lookup shared by concurrent first calls; a failed lookup is dropped
  // so the next call retries it.
  private keyOrganizationId(): Promise<string> {
    if (!this.apiKey) {
      return Promise.reject(
        new BadRequestError('organizationId is required with jwtToken authentication', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' }),
      )
    }
    this.keyOrganization ??= this.currentApiKey().then(
      (key) => key.context.orgId,
      (error: unknown) => {
        this.keyOrganization = undefined
        throw error
      },
    )
    return this.keyOrganization
  }

  /**
   * Create a Linux sandbox from a registered image name or `img_…` id.
   * Repeating the same `name` and request (same options) at the same regional
   * API endpoint is a permanent get-or-create operation, including a failed
   * sandbox until it is deleted. Changed options give 409; an explicit
   * `idempotencyKey` wins over the name-derived key.
   * Capacity refusals (HTTP 503, or 429 except `LIMIT_EXCEEDED`) retry with
   * the same body and idempotency key. `waitSeconds` (default 60) is one
   * admission/readiness budget; 0 disables retries and readiness, and a value
   * above the timer maximum is unlimited. A server retry hint is honored;
   * otherwise pauses double from 1 to at most 10 seconds. Other errors throw.
   * The budget admits attempts, never cancels an admitted POST. Only refused
   * attempts and retry pauses reduce readiness, along with the reported server
   * hold; the accepted POST's duration is not charged.
   *
   * Omitting the image (`create()` or `create(options)`) boots the platform
   * default image, the Linux image Daytona marks as default
   * (`images.list({ platform: 'true' })` shows it with `default: true`). When
   * no default is configured the create fails with
   * `DEFAULT_IMAGE_NOT_CONFIGURED` (400). An empty or whitespace-only image is
   * still an error, thrown before any request.
   *
   * **Returned metadata.** The handle holds what the create response reports
   * (id, name, state, image, reservation, and the lifecycle policy when the
   * response carries one) plus what the request fixed (the class, the region,
   * an `img_` / `snap_` id you passed). The rest (`cpu`, `memory`, `disk` and their limits, `labels`,
   * `user`, ...) is `undefined` (unknown, not empty) until a detail read.
   * A terminal response (wire statuses `failed`, `lost`, `deleting` or `deleted`)
   * throws `SandboxTerminalStateError`, even with `waitSeconds: 0`. The error
   * exposes mapped `state`, wire `rawState`, and the server's `reason`.
   * Otherwise a create returns with no wait and no read when its response already
   * reports the sandbox started, when `waitSeconds` is 0, or when refused
   * attempts, retry pauses and the server's hold used up a finite `waitSeconds`. Otherwise it
   * waits as every wait does (the README's "How waits work"): a target state
   * the events stream reports ends it with no further request, except that a
   * macOS sandbox seen reaching `started` is read once more for its boot mode
   * and reservation; a terminal
   * report is confirmed by a first read only while budget remains (with the
   * budget spent, or when that read fails, the reported state stands; a read
   * that no longer finds the sandbox is not a failed read: it confirms a
   * reported `destroyed`, and otherwise ends the wait as not found), and a
   * report that read refutes is read again on a back-off while the stream
   * keeps repeating it; a wait still undecided goes on through the stream (a
   * bounded one with its final check) or, while no stream can decide, the
   * batched reads (which make no final check), except after the stream
   * refuses the credential (three `4401` closes in a row, or a stream ticket
   * refused with 401 or 403): that ends the wait with `AuthenticationError`
   * or the API's own error, with no batched reads; a plain read it makes (a confirming read made alone) fills
   * these fields in, while a batched read (confirming reads made together
   * included) updates only the fields its item carries.
   * A terminal state during the wait, or a sandbox no longer found, throws
   * `SandboxTerminalStateError` with `operation: 'create'` and `sandboxId`
   * for recovery (`get()` or `delete()`). Otherwise, once accepted, the call
   * returns the handle on a spent budget or an SDK or API read failure, with
   * no terminal report pending (refused
   * credentials and a closed client included). The
   * fallback batch rounds retry a transient failure within the budget; the
   * confirming reads and the final check's read do not. An unexpected error
   * that is not a `DaytonaError` and cancellation propagate. So call
   * `sandbox.refreshData()` before reading them. The
   * same holds for {@link createFromSnapshot}, {@link createFromBuild},
   * {@link createMacos}, {@link createWindows} and {@link createGpu}.
   *
   * An accepted create may wait queued for capacity (a `queued` status is
   * normal; no queue position or estimate is exposed) for up to
   * `createTimeoutSeconds` (server default: the organization's default queue
   * timeout when one is set, otherwise one day). A create never placed in
   * time throws `QueueTimeoutError` (a `SandboxTerminalStateError` with
   * `reason: 'queue_timed_out'`), also with `waitSeconds: 0` once the response
   * or an idempotent replay reports it; one placed but not booted in time
   * throws `SandboxTerminalStateError` with `reason: 'boot_timed_out'`. A
   * retry with the same idempotency key within one hour returns the same
   * failed sandbox: retry with a new key, or delete it first. `429`
   * `LIMIT_EXCEEDED` (`LimitExceededError`) is never retried; see that class
   * for which limit it names.
   *
   * When Linux sandboxes are not enabled for the organization, the API answers
   * `403` `FEATURE_NOT_ENABLED` (thrown as `FeatureNotEnabledError`).
   */
  public async create(): Promise<Sandbox>
  public async create(image: string | undefined, options?: CreateSandboxOptions): Promise<Sandbox>
  public async create(options: CreateSandboxOptions): Promise<Sandbox>
  public async create(imageOrOptions?: string | CreateSandboxOptions, maybeOptions?: CreateSandboxOptions): Promise<Sandbox> {
    return createSandbox(this.sandboxContext, linuxCreateRequest(imageOrOptions, maybeOptions))
  }

  /**
   * Create a sandbox from a snapshot.
   * Capacity refusals retry as on {@link create}, sharing `waitSeconds` with
   * readiness and preserving the request body and idempotency key.
   *
   * When Linux sandboxes are not enabled for the organization, the API answers
   * `403` `FEATURE_NOT_ENABLED` (thrown as `FeatureNotEnabledError`).
   */
  public async createFromSnapshot(snapshot: string, options: CreateSandboxFromSnapshotOptions = {}): Promise<Sandbox> {
    return createSandbox(this.sandboxContext, snapshotCreateRequest(snapshot, options))
  }

  /**
   * Create a macOS sandbox (`POST /sandboxes/macos`) on a Mac the organization
   * has reserved (`daytona.reservations`), from a macOS image name.
   * Capacity refusals retry as on {@link create}, sharing `waitSeconds` with
   * readiness and preserving the request body and idempotency key.
   * `reservation` picks the Mac reservation: omitted uses any fitting reservation of the
   * organization in the region (or lets the organization's auto-reserve buy
   * one), `'new'` buys a reservation of the cheapest model that fits, and a
   * reservation id uses only that reservation. With no reservation to use it fails
   * with `ConflictError` (`NO_ACTIVE_RESERVATION`, `NO_FREE_SLOT`,
   * `MAC_DISK_FULL`, `AUTO_RESERVE_LIMIT_REACHED`, `NO_MAC_AVAILABLE`).
   * `RESERVATION_UNAVAILABLE`, also a `ConflictError`, means that the Mac of the
   * reservation you named isn't starting sandboxes at the moment: create without
   * `reservation` to use another of your Macs, or name another reservation.
   * A reservation it buys (`reservation: 'new'` or auto-reserve) throws `LimitExceededError` (a `RateLimitError`) with `limit === 'max_mac_reservations'` when the organization holds its Mac reservation limit.
   * `resources.cpu` (cores), `resources.memoryMib` and `resources.diskMib` (integer MiB)
   * size the sandbox; each omitted
   * axis uses the Mac model's default size (`defaultSize` in `macModels.list()`);
   * a create from a captured image that omits `diskMib` gets the image's disk size, and a smaller
   * `diskMib` is refused. The size is fixed at creation, and the sandbox reports
   * it once a Mac takes the sandbox. `name`,
   * `idempotencyKey`, `waitSeconds` and `createTimeoutSeconds` behave as on
   * {@link create}. `networkPolicy` sets the outbound network policy as on
   * {@link create}; a sandbox with a policy runs only on a Mac that can
   * enforce it. When `networkPolicy.outboundProxy.transparentTcp` is `true`,
   * or the image received stand-in addresses, use an existing reservation
   * on a supported Mac and omit `volumes`. Neither `'new'` nor auto-reserve is available.
   *
   * Creating macOS sandboxes must be enabled for the organization;
   * otherwise the API answers `403` `FEATURE_NOT_ENABLED`
   * (thrown as `FeatureNotEnabledError`).
   *
   * Find regions and their regional API endpoints with `daytona region list` (the CLI);
   * discover Mac models and prices with `macModels.catalog({ region: '<region>' })`.
   * To select a regional API endpoint, set `DAYTONA_V2_API_URL` before creating
   * the client. An API that does not serve the region answers `ConflictError`;
   * the SDK does not reroute.
   */
  public async createMacos(image: string, options: CreateMacosSandboxOptions = {}): Promise<Sandbox> {
    return createSandbox(this.sandboxContext, macosCreateRequest(image, options))
  }

  /**
   * Create a Windows sandbox (`POST /sandboxes/windows`) from a Windows image
   * name or `img_…` id.
   * Capacity refusals retry as on {@link create}, sharing `waitSeconds` with
   * readiness and preserving the request body and idempotency key.
   *
   * `resources` sizes the sandbox as on {@link create} (cores and integer
   * MiB). The sandbox boots with `cpuMax * 2` vCPUs; `cpuMax` is at most 16
   * cores, which is also the default.
   *
   * `persistent` keeps the disk across stop and start. A lifecycle policy's
   * `stop` and `pause` actions need a persistent sandbox, and the API accepts
   * `pause` only where Windows pause is enabled for the organization.
   * `wakeOnRequest` is Linux only.
   *
   * `networkPolicy` applies from the sandbox's first boot. The API refuses
   * with `400` (`BadRequestError`) an `outboundProxy` and
   * `passthroughDomains`. While domain rules are not available on Windows
   * sandboxes, it also refuses `allowDomains`, and any policy together with
   * `secrets`.
   *
   * An operation a Windows sandbox does not support throws
   * `NotSupportedForClassError` (409). Every other option, the wait, and the
   * returned handle behave as on {@link create}.
   *
   * Creating Windows sandboxes requires Windows access enabled for the
   * organization; otherwise the API answers `403` `FEATURE_NOT_ENABLED`
   * (thrown as `FeatureNotEnabledError`).
   */
  public async createWindows(image: string, options: CreateWindowsSandboxOptions = {}): Promise<Sandbox> {
    return createSandbox(this.sandboxContext, windowsCreateRequest(image, options))
  }

  /**
   * Create a GPU sandbox (`POST /sandboxes/gpu`) from a registered image name
   * or `img_…` id.
   * Capacity refusals retry as on {@link create}, sharing `waitSeconds` with
   * readiness and preserving the request body and idempotency key.
   *
   * `gpuType` picks the accelerator: a {@link GpuType} such as `'gb10'`, any
   * other type name (sent unchanged, so a type newer than this SDK works
   * without an upgrade), or a list of them in order of preference. Omitted,
   * the platform's default type is used. `gpuCount` is the number of GPUs to
   * attach (default 1). Only their shape is checked locally (an integer
   * count; type names that are strings with no lone surrogate); the API
   * validates the values and answers `400` with the valid ones.
   *
   * `'gb10'` takes a whole NVIDIA DGX Spark. The API currently refuses with
   * `400` (`BadRequestError`) a GB10 create whose `gpuCount` is not 1, whose
   * `gpuType` lists GB10 beside another type, whose image was not imported
   * from a registry, or that sets `env`, `secrets`, `user`, `ports` or
   * `volumes`. A Spark runs one sandbox at a time: when every Spark in the
   * region holds one, the create throws `ServiceUnavailableError`, which is
   * retryable.
   *
   * The handle's `sandboxClass` stays `undefined` until a read of the sandbox
   * reports it (`refreshData()`, or a read made by the wait): the class
   * can depend on the type the API picked (a GB10 sandbox is expected to
   * report `'linux'`).
   * A waiting `fork()` reads it first, as it does for any handle whose class
   * is not known.
   *
   * GPU sandboxes are never persistent and run on fixed hardware, so there is
   * no `persistent`, `spot`, `cpuArch` or `cpuType`; `stop()`, `start()` and
   * `pause()` do not apply to the sandbox, and a lifecycle policy with
   * `onTimeout: 'stop'` or `'pause'` is refused. Every other option, the wait,
   * and the returned handle behave as on {@link create}.
   *
   * Creating GPU sandboxes requires GPU access enabled for the organization;
   * otherwise the API answers `403` `FEATURE_NOT_ENABLED` (thrown as
   * `FeatureNotEnabledError`). While its GPU access is under review the API
   * answers `403` `GPU_ACCESS_UNDER_REVIEW` (`ForbiddenError`), and without a
   * paid balance that covers GPU usage `402` `INSUFFICIENT_BALANCE` (a
   * `DaytonaError` with that `code`).
   */
  public async createGpu(image: string, options: CreateGpuSandboxOptions = {}): Promise<Sandbox> {
    return createSandbox(this.sandboxContext, gpuCreateRequest(image, options))
  }

  /**
   * Build an anonymous image, wait for it, then create the sandbox from it.
   * Only the sandbox submission retries capacity refusals as on {@link create};
   * its `waitSeconds` covers admission and readiness, not the separate build.
   * `region` selects the region for BOTH legs: a Dockerfile-built image lives
   * in one region and can only boot there, so it is built where the
   * sandbox will run. `buildTimeoutSeconds` bounds the image build separately;
   * the sandbox create always receives the caller's full `waitSeconds`.
   * For a Dockerfile build, an explicit positive `createTimeoutSeconds` budgets
   * waiting for a builder and then sandbox capacity, excluding the build's
   * reported run time (with no last build reported, the whole image wait counts). It starts
   * after build submission and the first status read of the image, not during
   * local uploads. A pending image that
   * spends that budget, or a ready image with less than one second remaining,
   * throws `ImageBuildTimeoutError`; no sandbox is created. At sandbox create,
   * `createTimeoutSeconds` is replaced by the remaining budget; `waitSeconds`
   * stays unchanged. Omitted or `null`
   * keeps the server default, and `-1` keeps the server maximum, for the
   * sandbox create step only. An explicit `0` throws `BadRequestError` before
   * build submission, for any builder.
   * For a bare registry import, only `buildTimeoutSeconds` bounds the image wait;
   * the full create timeout applies to the sandbox step.
   * Local files are archived and uploaded before submission. Each part upload
   * fails once no bytes move for the client's request timeout (0: never); each
   * completion attempt uses the greater of that timeout and 600 seconds (0: no
   * bound). No total deadline bounds the upload. A suspended organization
   * (`OrgSuspendedError`) or a project at its monthly budget
   * (`ProjectBudgetExceededError`) refuses a new Dockerfile build; a bare
   * registry builder is an import, not refused there, and only the sandbox
   * create can refuse it.
   */
  public async createFromBuild(builder: ImageBuilder, options: CreateFromBuildOptions = {}): Promise<Sandbox> {
    const { image, createOptions, desktop } = await buildSandboxImage(this.images, builder, options)
    return createSandbox(this.sandboxContext, linuxCreateRequest(image.id, createOptions, desktop))
  }

  private get sandboxContext(): SandboxClientContext {
    return { api: this.api, buildSandbox: (source, options) => this.buildSandbox(source, options), searchProbe: this.sandboxSearchProbe }
  }

  // Every caller passes API data (create response, get/list sandbox details)
  // or a bare id, so the input's toolbox URL is trusted here — and only here.
  private buildSandbox(sandboxOrId: SandboxDto | SandboxInfo | string, options: SandboxConnectOptions = {}): Sandbox {
    const fromApi: SandboxConnectOptionsFromCreate = { ...options, toolboxUrlFromApi: true }
    return new Sandbox(INTERNAL, { sandbox: sandboxOrId, api: this.api, apiKey: this.apiKey, options: fromApi, requestTimeout: this.api.defaults.timeout, httpOptions: this.httpOptions, hub: this.acquireHub() })
  }

  /**
   * Find every live sandbox created with `{ name }`, across all matching pages.
   *
   * Uses the exact `labels.name` value every `create*({ name })` stamps. Names
   * are not unique, so this is an array: a get-or-create caller takes `[0]`
   * when it is non-empty and calls `create(image, { name })` otherwise — and
   * because that create derives the same key as the first one, a lost race
   * between two such callers still yields one sandbox. Sandboxes that are
   * `deleted` or `deleting` are left out. The lookup goes through sandbox
   * search, where a new sandbox appears shortly after its create, and a
   * deployment without search answers {@link SearchNotConfiguredError} (501).
   *
   * This all-matches lookup is the exception to the one-page list rule.
   * `region` selects a region the way it selects one for a create: a named
   * region returns only sandboxes in that region (sent as the search's
   * `region_ids` filter, alongside the selector a create sends; an unknown
   * region is the API's 400). Omitting it, a blank value or `'local'`
   * applies no region filter: every region is searched.
   */
  public async findByName(name: string, options: FindByNameOptions = {}): Promise<readonly Sandbox[]> {
    return findSandboxesByName(this.sandboxContext, name, options)
  }

  /** Fetch a sandbox by id. */
  public async get(id: string, options: SandboxConnectOptions = {}): Promise<Sandbox> {
    return getSandbox(this.sandboxContext, id, options)
  }

  /**
   * List sandboxes as one page `{ items, nextCursor }`.
   *
   * `cursor` and `limit` are the only options. One page, newest first, read
   * from `GET /sandboxes/search` (every region) and, on a deployment without
   * search, from `GET /sandboxes`. Where search serves the list it is
   * eventually consistent: a sandbox you just created may be missing until
   * the index catches up ({@link get} reads it at once). Walk further pages with
   * {@link iter} or the returned cursor.
   *
   * Use {@link search} for filters, prefixes, resource bounds, and sorting.
   */
  public async list(options: ListSandboxesOptions = {}): Promise<ListResult<Sandbox>> {
    return listSandboxes(this.sandboxContext, options)
  }

  /**
   * Every sandbox, reading page by page. The total scales with the
   * organization's running quota plus up to ten times that in queued creates,
   * plus about a day of creates that timed out in the queue (they stay
   * listed as `error` until deleted): consume it as a stream rather than
   * collecting it whole.
   */
  public async *iter(options: ListSandboxesOptions = {}): AsyncIterable<Sandbox> {
    options = snapshotOptions('ListSandboxesOptions', options, LIST_KEYS) ?? {}
    yield* iterPages((cursor) => this.list({ ...options, cursor }), options.cursor)
  }

  /**
   * Search sandboxes across every region (`GET /sandboxes/search`).
   *
   * Every option is optional and they combine as AND; an omitted option is
   * no filter, while an empty `states` / `sandboxClass` / `region` array or
   * empty `labels` is refused (`BadRequestError`) rather than read as no
   * filter. `q` is free text
   * matched word by word: a sandbox matches when any word of `q` is a word of
   * its name or image reference (whole words, no prefix matching), and a `q`
   * shaped like a sandbox id also matches that sandbox. Results follow
   * `sort` / `order` only, never relevance. `namePrefix`/`idPrefix` select prefixes.
   * `states`, `sandboxClass`, and `region` accept a single value or a list
   * (any-of); a `region` that contains other regions (a geo group, or `earth`)
   * matches every region inside it. States use public names such as `started`; `creating` matches
   * pending or assigned sandboxes, and `error` matches failed or lost sandboxes.
   * `unknown` is not searchable. `labels` is a containment match; the
   * `min*`/`max*` bounds are inclusive, the `*StartAt` timestamp bounds are
   * inclusive and the `*EndAt` bounds are exclusive, timestamps as RFC 3339
   * timestamps without a leap second (year 0001-9999, a real calendar date) or
   * `Date` objects in those years (a `Date` is serialized in UTC — a whole day is
   * `createdStartAt` that day and `createdEndAt` the next). `sort` defaults to `created_at` and
   * `order` to `desc`; `limit` must be an integer from 1 to 200, else
   * `BadRequestError` before any request. Resolves to a
   * {@link SearchResult} whose `items` are the same {@link Sandbox} handles
   * {@link list} returns.
   *
   * Consistency: search is **eventually consistent**. A create,
   * update or delete may not appear immediately, so a sandbox you just
   * created may not be in the result yet — use {@link get} for
   * read-your-writes. Results span every region.
   *
   * Cursor: `nextCursor` is opaque and bound to the exact filter and sort that
   * produced it — presenting it with a different filter or sort is a 400, never
   * a silent reset. Paging is best-effort under concurrent mutation: a sandbox
   * whose sort field (`name`,
   * `memory_mib`, `updated_at`, ...) changes between two page fetches can appear on
   * both pages or on neither, and creates or deletes mid-walk shift later pages.
   *
   * Errors: 400 ({@link BadRequestError}) for a malformed or mismatched cursor,
   * an unknown `states`/`sandboxClass`/`sort` value or region, a non-object `labels` or one
   * with an empty key, or a `min` above its `max`; 501 ({@link SearchNotConfiguredError} with
   * `code === 'SEARCH_NOT_CONFIGURED'`) when search is not configured;
   * 503 ({@link SearchUnavailableError} with `code === 'SEARCH_UNAVAILABLE'`)
   * when search is unavailable. The error body is the unified envelope
   * `{ code, message, source, trace_id }` — the class is dispatched from
   * `(source, code)`. On 501 callers may fall back to {@link list}, which
   * reads the plain list route on a deployment without search — without
   * search options: `list()` takes only `cursor` and `limit`, so the fallback
   * returns every sandbox unfiltered.
   */
  public async search(options: SearchSandboxesOptions = {}): Promise<SearchResult<Sandbox>> {
    return searchSandboxes(this.sandboxContext, options)
  }

  /**
   * Every sandbox {@link search} matches, walking its pages one by one.
   *
   * Takes {@link search}'s options (`limit` is the page size; `cursor` starts
   * the walk at that page) and reads one page per step, only as far as the
   * caller iterates. Pages are retried and resumed as {@link iter}'s are: a
   * transient failure is read again, up to three reads, and the error that
   * ends the walk carries `pageCursor`; `searchIter({ ...options, cursor:
   * error.pageCursor })` resumes with that page. A next cursor already seen
   * ends the walk. Search is eventually consistent (see {@link search}).
   */
  public async *searchIter(options: SearchSandboxesOptions = {}): AsyncIterable<Sandbox> {
    yield* searchSandboxesIter(this.sandboxContext, options)
  }

  /**
   * Submit a cold-start request without a preliminary read, then wait for started.
   * Discards paused memory; use `resume()` to preserve it. The API decides
   * whether running or transitioning sandboxes can start; typed refusals propagate.
   * HTTP 503 and 429 except `LIMIT_EXCEEDED` retry as {@link Sandbox.start}
   * describes; only refused attempts and pauses reduce readiness (0 is unlimited).
   * The accepted start waits for capacity up to `queueTimeoutSeconds` and
   * throws `QueueTimeoutError` when none was found in time, as
   * {@link Sandbox.start} describes.
   */
  public async start(sandbox: Sandbox | string, options: WakeOptions = {}): Promise<void> { await this.resolveWithHub(sandbox).start(options) }
  /** Stop and wait for `stopped`; also cancels a pending start, resume or restart (see {@link Sandbox.stop}). */
  public async stop(sandbox: Sandbox | string, options: LifecycleWaitOptions = {}): Promise<void> { await this.resolveWithHub(sandbox).stop(options) }
  public async pause(sandbox: Sandbox | string, options: LifecycleWaitOptions = {}): Promise<void> { await this.resolveWithHub(sandbox).pause(options) }
  /**
   * Resume a paused sandbox with its saved memory and running processes.
   * Capacity refusals retry as {@link Sandbox.resume} describes, sharing
   * `timeoutSeconds` with readiness (0 leaves both unlimited); the accepted
   * resume waits for capacity up to `queueTimeoutSeconds`.
   */
  public async resume(sandbox: Sandbox | string, options: WakeOptions = {}): Promise<void> { await this.resolveWithHub(sandbox).resume(options) }
  /** Restart and wait until it is up again; the start waits for capacity up to `queueTimeoutSeconds` (see {@link Sandbox.restart}). */
  public async restart(sandbox: Sandbox | string, options: WakeOptions = {}): Promise<void> { await this.resolveWithHub(sandbox).restart(options) }
  /**
   * Delete and wait for completion; also cancels a queued or booting create.
   * Deleting the sandbox's image or snapshot right afterwards may still be
   * refused with 409 for a while; see `Sandbox.delete()`.
   */
  public async delete(sandbox: Sandbox | string, options: LifecycleWaitOptions = {}): Promise<void> { await this.resolveWithHub(sandbox).delete(options) }

  private resolveWithHub(sandbox: Sandbox | string): Sandbox {
    // A bare id is a metadata-less handle for the by-id API operations
    // (no toolbox URL, no fetch); a sandbox object comes from create/get/list.
    if (typeof sandbox === 'string' && !isBlank(sandbox)) {
      // The id goes into request paths: refused like any path value.
      pathSegment(sandbox, 'sandbox')
      return this.buildSandbox(sandbox)
    }
    // A wrong type or a blank id is refused before any request, as in Python.
    if (!(sandbox instanceof Sandbox)) throw badRequest('sandbox must be a Sandbox or a non-empty sandbox id')
    if (this.closed) throw new ClientClosedError()
    const hub = this.acquireHub()
    if (hub !== undefined) sandbox.attachHub(hub)
    return sandbox
  }
}
