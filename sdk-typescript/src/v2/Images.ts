/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { optionalQueryText, pageParams } from './pageParams.js'
import { pathSegment } from './pathSegment.js'
import { isBlank } from './pyText.js'
import { frozenPage } from './frozen.js'
import { listPage } from './listPage.js'
import { SearchProbe, refuseSearchName, searchOrList } from './searchFirst.js'
import type { AxiosInstance } from 'axios'
import { concealFields, credentialSafeDiagnostics } from '../diagnostics.js'
import { followBuildLogs } from './BuildLogs.js'
import type { BuildLogFollowOptions, BuildLogFollowResult } from './BuildLogs.js'
import { Image, ImageBuilder, Snapshot, buildImageRequest, imageOptionsBody, isImageBuilder, mapImageBuild } from './Image.js'
import { contextUploadRuntime, uploadBuildContext } from './contextUpload.js'
import { archiveBuilder, archiveDirectory, isContextDirectory } from './contextArchive.js'
import { localSourcesOf } from './ImageBuilder.js'
import { expandHome } from './builderLocalSource.js'
import type { BuildContext } from './contextUpload.js'
import { HttpTransport, boundedRequestTimeout, closedSignalOf, ensureOpenOf, isRequestBudgetTimeout, sleep, strictUriEncode, transportFromAxiosInstance } from './http.js'
import { acknowledgedId, checkResponse } from './responseFields.js'
import type { HttpTransportConfig } from './http.js'
import type * as api from './gen/api-types.js'
import type { BuildImageOptions, ImageBuild, ListImageBuildsOptions, ListResult } from './types.js'
import { ImageBuildFailedError, RequestTimeoutError } from './errors/DaytonaError.js'
import { MAX_TIMER_DELAY_MS, assertKnownOptions, badRequest, idempotencyKeyText, optionalSeconds, optionKeys, snapshotOptions, waitDeadline } from './options.js'
import { getArtifact } from './artifactOptions.js'
import { ReadRetry } from './readRetry.js'
import { retrySandboxTransition } from './sandboxTransitionRetry.js'
import type { GetArtifactOptions } from './artifactOptions.js'
import { INTERNAL, assertInternal } from './internal.js'
import type { Internal } from './internal.js'
import { iterPages } from './pages.js'

export type { GetArtifactOptions } from './artifactOptions.js'

export interface ImageCopy {
  readonly id: string
  readonly status: string
  readonly error: string | null
}

interface ImageCopyLocation {
  readonly organizationId: string
  readonly destinationProjectId: string
  readonly regionId: string
}

export interface CreateImageCopyOptions extends ImageCopyLocation {
  readonly sourceProjectId: string
  readonly name: string
  /** Reuse this UUID when retrying the same request. */
  readonly idempotencyKey: string
}

export interface GetImageCopyOptions extends ImageCopyLocation {
  readonly wait?: 'pending' | 'ready' | 'failed'
  /** Server wait in milliseconds. Defaults to 30000, capped at 60000. Zero reads immediately. */
  readonly timeoutMs?: number
}

const COPY_LOCATION = { organizationId: true, destinationProjectId: true, regionId: true } as const
const CREATE_COPY_KEYS = optionKeys<CreateImageCopyOptions>()({ ...COPY_LOCATION, sourceProjectId: true, name: true, idempotencyKey: true })
const GET_COPY_KEYS = optionKeys<GetImageCopyOptions>()({ ...COPY_LOCATION, wait: true, timeoutMs: true })

function imageCopy(value: unknown): ImageCopy {
  const response = checkResponse<api.ImageCopy>(value, { id: 'string', status: 'string', error: 'string?' }, 'image copy')
  return Object.freeze({ id: response.id, status: response.status, error: response.error ?? null })
}

export interface ListImagesOptions {
  readonly cursor?: string
  readonly limit?: number
  readonly name?: string
  readonly anonymous?: boolean
  readonly sandboxId?: string
  /**
   * `'false'` (the server default) lists the project's own images, `'true'`
   * only the non-deprecated platform images the deployment publishes to every
   * project (the default one, if the deployment has one, carries
   * `default: true`), and `'any'` both. A deployment may publish no platform images, or no default:
   * then create from an image you register with `pull()` or `build()`.
   */
  readonly platform?: 'true' | 'false' | 'any'
}

export interface ImagePullOptions extends BuildImageOptions {
  readonly wait?: boolean
  /** Total pull budget in seconds; omitted, zero or a value above about 24.8 days is unbounded. */
  readonly timeoutSeconds?: number
}

const BUILD_IMAGE_OPTION_KEYS = optionKeys<BuildImageOptions>()({ name: true, idleExpirySeconds: true, region: true, cpuArch: true })
export type BuildFromContextOptions = BuildImageOptions & {
  /** The Dockerfile's path inside the archive (default `Dockerfile`). */
  readonly dockerfile?: string
  /**
   * Bounds the build request that follows the upload, in seconds, replacing
   * the client's request timeout for it; `0`, or a value above about 24.8
   * days, is no limit. The upload keeps its own bounds.
   */
  readonly timeoutSeconds?: number
}

const BUILD_FROM_CONTEXT_OPTION_KEYS = optionKeys<BuildFromContextOptions>()({ ...BUILD_IMAGE_OPTION_KEYS, dockerfile: true, timeoutSeconds: true })
const IMAGE_PULL_OPTION_KEYS = optionKeys<ImagePullOptions>()({ ...BUILD_IMAGE_OPTION_KEYS, wait: true, timeoutSeconds: true })
const LIST_IMAGES_OPTION_KEYS = optionKeys<ListImagesOptions>()({ cursor: true, limit: true, name: true, anonymous: true, sandboxId: true, platform: true })
const LIST_IMAGE_BUILDS_OPTION_KEYS = optionKeys<ListImageBuildsOptions>()({ cursor: true, limit: true })

// A per-call timeout in seconds as axios milliseconds: `0`, or a value above
// the longest timer, is no limit, as for every 2.x timeout.
function axiosTimeoutMs(timeoutSeconds: number): number {
  const timeoutMs = Math.ceil(timeoutSeconds * 1000)
  return timeoutMs > MAX_TIMER_DELAY_MS ? 0 : timeoutMs
}

const IMAGE_LONGPOLL_MAX_MS = 60_000
const IMAGE_POLL_MIN_INTERVAL_MS = 1_000
const IMAGE_HOLD_READ_SLACK_MS = 5_000

// Python's `anonymous` defaults to `False` (the contract's default) and refuses
// `None`, so `null` is refused here too; only an omitted value takes the default.
function listImagesAnonymous(value: unknown): boolean | undefined {
  if (value === undefined) return undefined
  if (typeof value !== 'boolean') throw badRequest('anonymous must be a boolean')
  return value
}

// The contract's values only: SDK inputs are closed.
function listImagesPlatform(value: unknown): 'true' | 'false' | 'any' | undefined {
  if (value === undefined || value === null) return undefined
  if (value !== 'true' && value !== 'false' && value !== 'any') throw badRequest('platform must be "true", "false" or "any"')
  return value
}

export class ImagesService {
  private resolvedApiTransport?: HttpTransport
  private readonly searchProbe = new SearchProbe()

  /** @internal */
  constructor(
    token: Internal,
    http: AxiosInstance,
    apiTransport?: HttpTransport | HttpTransportConfig,
  )
  /** Built by the SDK: get it from the client or a sandbox. */
  constructor(token: Internal, init: never)
  constructor(
    token: Internal,
    private readonly http: AxiosInstance,
    private readonly apiTransport?: HttpTransport | HttpTransportConfig,
  ) {
    assertInternal(token, 'ImagesService')
    concealFields(this, ['apiTransport', 'resolvedApiTransport'])
    credentialSafeDiagnostics(this, () => ({ type: 'ImagesService' }))
  }

  private getApiTransport(): HttpTransport {
    if (this.apiTransport instanceof HttpTransport) return this.apiTransport
    this.resolvedApiTransport ??= transportFromAxiosInstance(this.http, this.apiTransport)
    return this.resolvedApiTransport
  }

  /**
   * Follow an image's build by its ID or name. `'search'` cannot be followed
   * by name (`GET /images/search` is the search route): it throws a
   * `BadRequestError` before any request; follow such an image by its ID.
   */
  public async followBuildLogs(imageId: string, options: BuildLogFollowOptions): Promise<BuildLogFollowResult> {
    refuseSearchName(imageId, 'image')
    return followBuildLogs(this.getApiTransport(), `/images/${pathSegment(imageId, 'imageId')}/build-logs-url`, options)
  }

  /**
   * Submit a builder without waiting for the image to become ready.
   * Local files are archived and uploaded first, with the same timeouts as
   * `buildFromContext`. With local files, `name` and `idleExpirySeconds` cannot
   * be combined: idle expiry applies only to anonymous images.
   * A submission that would start a new Dockerfile build throws
   * `OrgSuspendedError` for a suspended organization and
   * `ProjectBudgetExceededError` for a project at its monthly budget.
   * A bare registry builder (`ImageBuilder.fromRegistry(...)` with no further
   * steps) is an import, which starts no build and is not refused.
   */
  public async build(builder: ImageBuilder, options: BuildImageOptions = {}): Promise<Image> {
    if (!isImageBuilder(builder)) throw badRequest('images.build() takes an ImageBuilder (ImageBuilder.fromDockerfile(...), .fromRegistry(...))')
    assertKnownOptions('BuildImageOptions', options, BUILD_IMAGE_OPTION_KEYS)
    // Validate every image option before inspecting or reading any local file.
    const request = buildImageRequest(builder, options)
    if (localSourcesOf(builder).length !== 0) {
      if (request.name !== undefined && request.idle_expiry_seconds !== undefined) {
        throw badRequest('idleExpirySeconds applies only to an anonymous image; omit name or idleExpirySeconds')
      }
      const archive = await archiveBuilder(builder)
      try { return await this.buildFromContext(archive.path, options) } finally { await archive.cleanup() }
    }
    const { data } = await this.http.post<api.CreateImageResponse>('/images', request)
    // Checked before the read: no request ever goes to /images/undefined.
    return this.get(acknowledgedId(data, 'image create'))
  }

  /**
   * Build an image from a Dockerfile inside a build-context tar archive: its
   * bytes (an `ArrayBuffer` or any view), a `Blob`, or (Node.js) the path of a
   * `.tar` file or directory, up to 1 GiB.
   * Directories honour the Dockerfile-specific ignore file, else `.dockerignore`.
   * `dockerfile` is the Dockerfile's path inside it (default `Dockerfile`).
   * The archive is uploaded straight to storage in parts and verified by the
   * API before the build starts; an identical archive the project already
   * uploaded is reused without uploading it again. `name` and
   * `idleExpirySeconds` cannot be combined: idle expiry applies only to
   * anonymous images. `timeoutSeconds` bounds the build request after the
   * upload (see {@link BuildFromContextOptions}). Resolves once the build is
   * submitted; wait with `get(id, { wait: 'ready' })`. A suspended
   * organization or a project at its monthly budget refuses a new Dockerfile
   * build, as in {@link build}.
   */
  public async buildFromContext(context: BuildContext, options: BuildFromContextOptions = {}): Promise<Image> {
    assertKnownOptions('BuildFromContextOptions', options, BUILD_FROM_CONTEXT_OPTION_KEYS)
    // Checked before filesystem access or upload, as build() checks before its request.
    const imageOptions = imageOptionsBody(options)
    // Checked before the upload: the API refuses the pair only at the build.
    if (imageOptions.name !== undefined && imageOptions.idle_expiry_seconds !== undefined) {
      throw badRequest('idleExpirySeconds applies only to an anonymous image; omit name or idleExpirySeconds')
    }
    // Checked before the upload, as build() checks them before its request.
    const timeoutSeconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds)
    // images.build() archives builders; here a context is bytes, a Blob or a
    // path. Checked where Python checks it, so both report the same error first.
    if (isImageBuilder(context)) {
      throw badRequest('buildFromContext() takes the bytes, Blob or path of a build context; build an ImageBuilder with images.build()')
    }
    const dockerfile = options.dockerfile ?? 'Dockerfile'
    if (typeof dockerfile !== 'string' || isBlank(dockerfile)) throw badRequest('dockerfile must be a non-empty path')
    const expanded = typeof context === 'string' && contextUploadRuntime.isNode() ? expandHome(context) : context
    if (typeof expanded === 'string' && await isContextDirectory(expanded)) {
      const archive = await archiveDirectory(expanded, dockerfile)
      try { return await this.buildFromContext(archive.path, options) } finally { await archive.cleanup() }
    }
    const upload = await uploadBuildContext(this.http, expanded, { dockerfile, region: imageOptions.region_id })
    const request: api.CreateImageRequest = {
      ...imageOptions,
      // The build must name the region the upload was verified in.
      context_upload_id: upload.id,
      region_id: upload.regionId,
    }
    const { data } = await this.http.post<api.CreateImageResponse>('/images', request, timeoutSeconds === undefined ? undefined : { timeout: axiosTimeoutMs(timeoutSeconds) })
    // Checked before the read: no request ever goes to /images/undefined.
    return this.get(acknowledgedId(data, 'image create'))
  }

  /**
   * List images, one page. Reads `GET /images/search` (every region,
   * eventually consistent: an image you just created may be missing until
   * the index catches up; `get()` reads it at once) and, on a deployment without search,
   * `GET /images`.
   */
  public async list(options: ListImagesOptions = {}): Promise<ListResult<Image>> {
    options = snapshotOptions('ListImagesOptions', options, LIST_IMAGES_OPTION_KEYS) ?? {}
    const params = {
      ...pageParams(options.cursor, options.limit),
      name: optionalQueryText(options.name, 'name'),
      anonymous: listImagesAnonymous(options.anonymous),
      sandbox_id: optionalQueryText(options.sandboxId, 'sandboxId'),
      platform: listImagesPlatform(options.platform),
    }
    const data = await searchOrList<api.ImageSearchPage | api.ImagePage>(
      () => this.http.get<api.ImageSearchPage>('/images/search', { params }).then((response) => response.data),
      () => this.http.get<api.ImagePage>('/images', { params }).then((response) => response.data),
      this.searchProbe,
    )
    const page = listPage<api.ImageListItem>(data, 'images', 'image list')
    return frozenPage({ items: page.items.map((image) => new Image(INTERNAL, image)), nextCursor: page.nextCursor })
  }

  public async *iter(options: ListImagesOptions = {}): AsyncIterable<Image> {
    options = snapshotOptions('ListImagesOptions', options, LIST_IMAGES_OPTION_KEYS) ?? {}
    yield* iterPages((cursor) => this.list({ ...options, cursor }), options.cursor)
  }

  /**
   * One page of an image's builds, by the image's ID or name, newest first.
   * Each build is one run of the image's Dockerfile on a dedicated builder.
   * An image that was not built from a Dockerfile has no builds. An image
   * that does not exist throws `NotFoundError`.
   */
  public async listBuilds(image: string, options: ListImageBuildsOptions = {}): Promise<ListResult<ImageBuild>> {
    const path = `/images/${pathSegment(image, 'image')}/builds`
    options = snapshotOptions('ListImageBuildsOptions', options, LIST_IMAGE_BUILDS_OPTION_KEYS) ?? {}
    const params = pageParams(options.cursor, options.limit)
    const data = await this.http.get<api.ImageBuildPage>(path, { params }).then((response) => response.data)
    const page = listPage<api.ImageBuild>(data, 'image_builds', 'image build list')
    return frozenPage({ items: page.items.map(mapImageBuild), nextCursor: page.nextCursor })
  }

  /** Every build of an image, newest first, reading page by page. */
  public async *iterBuilds(image: string, options: ListImageBuildsOptions = {}): AsyncIterable<ImageBuild> {
    options = snapshotOptions('ListImageBuildsOptions', options, LIST_IMAGE_BUILDS_OPTION_KEYS) ?? {}
    yield* iterPages((cursor) => this.listBuilds(image, { ...options, cursor }), options.cursor)
  }

  /**
   * Fetch an image by ID or name. `'search'` cannot be looked up by name
   * (`GET /images/search` is the search route): it throws a
   * `BadRequestError` before any request; read such an image by its ID.
   */
  public async get(imageId: string, options: GetArtifactOptions = {}): Promise<Image> {
    refuseSearchName(imageId, 'image')
    return getArtifact(this.http, `/images/${pathSegment(imageId, 'imageId')}`, options,
      // SAFETY: the Image constructor checks the response against the contract.
      (data) => new Image(INTERNAL, data as api.ImageListItem))
  }

  /** Readiness observations sharing retry provenance and client-close cancellation. @internal */
  public createBuildObserver() {
    const retry = new ReadRetry(closedSignalOf(this.http))
    return {
      retry,
      get: (imageId: string, timeoutSeconds: number): Promise<Image> =>
        getArtifact(this.http, `/images/${pathSegment(imageId, 'imageId')}`, { wait: 'ready', timeoutSeconds },
          // SAFETY: the Image constructor checks the response against the contract.
          (data) => new Image(INTERNAL, data as api.ImageListItem), retry, true),
    } as const
  }

  /** Import a registry image and wait until ready by default. Omitted or zero timeoutSeconds, or one above about 24.8 days, is unbounded. */
  public async pull(ref: string, options: ImagePullOptions = {}): Promise<Image> {
    assertKnownOptions('ImagePullOptions', options, IMAGE_PULL_OPTION_KEYS)
    const wait: unknown = options.wait
    if (wait !== undefined && typeof wait !== 'boolean') throw badRequest('wait must be a boolean')
    const timeoutSeconds = optionalSeconds('timeoutSeconds', options.timeoutSeconds)
    // Omitted, 0, or above the timer maximum (about 24.8 days): no deadline.
    const deadline = waitDeadline(timeoutSeconds)
    // With `wait`, a read after the submission (the first lookup and every
    // readiness hold) that fails transiently is retried within the budget.
    const retry = new ReadRetry(closedSignalOf(this.http))
    const timeoutError = (cause?: unknown) => new RequestTimeoutError('image pull did not finish before timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', cause: retry.lastError ?? cause })
    const controller = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    let activeRequestUsesDeadline = false
    const armDeadline = (): void => {
      if (deadline === undefined) return
      const remaining = deadline - Date.now()
      if (remaining <= 0) controller.abort()
      // A deadline is never beyond the timer maximum; a timer that fires early re-checks.
      else timer = setTimeout(armDeadline, Math.ceil(remaining))
    }
    const requestOptions = (requestTimeout = this.http.defaults.timeout) => {
      const timeout = deadline === undefined ? requestTimeout : boundedRequestTimeout(deadline, requestTimeout)
      if (timeout === undefined || controller.signal.aborted) throw timeoutError()
      // Axios's timer can fire before the final clock tick, including rounded/equal budgets.
      activeRequestUsesDeadline = deadline !== undefined && timeout >= deadline - Date.now()
      return { timeout: timeout > MAX_TIMER_DELAY_MS ? 0 : timeout, signal: controller.signal }
    }
    const checkDeadline = (): void => {
      if (deadline !== undefined && Date.now() >= deadline) throw timeoutError()
    }
    armDeadline()
    try {
      const { data: response } = await this.http.post<api.CreateImageResponse>('/images', buildImageRequest(ImageBuilder.fromRegistry(ref), options), requestOptions())
      const submittedId = acknowledgedId(response, 'image create')
      const path = `/images/${pathSegment(submittedId, 'image id')}`
      // The lookup after the submission (a read, never the submission itself).
      const firstRead = async (): Promise<api.ImageListItem> => {
        for (;;) {
          try {
            return (await this.http.get<api.ImageListItem>(path, requestOptions())).data
          } catch (error) {
            if (options.wait === false || controller.signal.aborted || (activeRequestUsesDeadline && isRequestBudgetTimeout(error)) || !retry.note(error)) throw error
            await retry.pause(deadline)
          }
        }
      }
      const initial = await firstRead()
      retry.succeeded()
      checkDeadline()
      let image = new Image(INTERNAL, initial)
      if (options.wait === false) return image
      let lastPollStarted: number | undefined
      while (image.status !== 'ready' && image.status !== 'failed' && image.status !== 'error') {
        // An early non-terminal answer pauses up to a second before the next
        // hold, as `get(id, { wait: 'ready' })` does: no hot loop on a fast server.
        if (lastPollStarted !== undefined) {
          const pause = Math.min(IMAGE_POLL_MIN_INTERVAL_MS - (Date.now() - lastPollStarted), deadline === undefined ? Infinity : deadline - Date.now())
          if (pause > 0) await sleep(pause)
        }
        checkDeadline()
        lastPollStarted = Date.now()
        // A long poll is governed by the pull budget, not the request timeout:
        // the hold is the smaller of the remaining budget and the server's cap,
        // in whole milliseconds, and the read allows the hold plus slack.
        const hold = deadline === undefined ? undefined : Math.max(1, Math.min(Math.ceil(deadline - Date.now()), IMAGE_LONGPOLL_MAX_MS))
        const config = requestOptions(hold === undefined ? 0 : hold + IMAGE_HOLD_READ_SLACK_MS)
        let data: api.ImageListItem
        try {
          ({ data } = await this.http.get<api.ImageListItem>(`/images/${strictUriEncode(image.id)}`, {
            ...config,
            params: { wait: 'ready', timeout_ms: hold },
          }))
        } catch (error) {
          // A read the pull's deadline cut is the pull running out (below).
          if (controller.signal.aborted || (activeRequestUsesDeadline && isRequestBudgetTimeout(error)) || !retry.note(error)) throw error
          // Never sooner than the poll spacing, whatever the back-off.
          await retry.pause(deadline, lastPollStarted + IMAGE_POLL_MIN_INTERVAL_MS)
          continue
        }
        retry.succeeded()
        checkDeadline()
        image = new Image(INTERNAL, data)
      }
      if (image.status === 'failed' || image.status === 'error') {
        throw new ImageBuildFailedError(image.error ?? `image pull ${image.id} failed`, { statusCode: 409, code: 'IMAGE_BUILD_FAILED', source: 'SDK', imageId: image.id, buildError: image.error ?? undefined })
      }
      return image
    } catch (error) {
      // The pull's deadline caused this: its own signal fired, or the request
      // whose budget was the deadline's remainder ran out of it (axios' timer
      // can fire before the clock reads the deadline). A timeout an auth
      // provider raised on its own keeps its error.
      if (controller.signal.aborted || (isRequestBudgetTimeout(error) && (
        activeRequestUsesDeadline
        || (deadline !== undefined && Date.now() >= deadline)
      ))) throw timeoutError(error)
      throw error
    } finally {
      if (timer !== undefined) clearTimeout(timer)
    }
  }

  /**
   * Make a one-time copy in another project using an organization key granting copy:images.
   * Files and environment values travel with the image. Standard storage charges apply.
   * Changes and deletions in either project never affect the other image.
   */
  public async createCopy(sourceImageId: string, options: CreateImageCopyOptions): Promise<ImageCopy> {
    const request = snapshotOptions('CreateImageCopyOptions', options, CREATE_COPY_KEYS)
    if (!request) throw badRequest('CreateImageCopyOptions are required')
    const path = `/orgs/${pathSegment(request.organizationId, 'organizationId')}/image-copies`
    const body: api.CreateImageCopyRequest = {
      source_image_id: sourceImageId,
      source_project_id: request.sourceProjectId,
      destination_project_id: request.destinationProjectId,
      region_id: request.regionId,
      name: request.name,
    }
    const headers = { 'Idempotency-Key': idempotencyKeyText(request.idempotencyKey) }
    const { data } = await this.http.post<api.AsyncOperation>(path, body, { headers })
    return imageCopy(data)
  }

  /**
   * Read or wait once. A pending copy continues. To reuse a failed name,
   * delete the failed destination image and submit a new key.
   */
  public async getCopy(imageId: string, options: GetImageCopyOptions): Promise<ImageCopy> {
    const request = snapshotOptions('GetImageCopyOptions', options, GET_COPY_KEYS)
    if (!request) throw badRequest('GetImageCopyOptions are required')
    const { wait, timeoutMs } = request
    if (wait !== undefined && !['pending', 'ready', 'failed'].includes(wait)) throw badRequest('invalid image copy wait')
    if (timeoutMs !== undefined && (!Number.isSafeInteger(timeoutMs) || timeoutMs < 0)) throw badRequest('timeoutMs must be a non-negative integer')
    const path = `/orgs/${pathSegment(request.organizationId, 'organizationId')}/image-copies/${pathSegment(imageId, 'imageId')}`
    const params = {
      destination_project_id: request.destinationProjectId,
      region_id: request.regionId,
      wait,
      timeout_ms: timeoutMs === undefined ? undefined : Math.min(timeoutMs, IMAGE_LONGPOLL_MAX_MS),
    }
    const { data } = await this.http.get<api.ImageCopy>(path, { params, timeout: wait === undefined ? undefined : IMAGE_LONGPOLL_MAX_MS + IMAGE_HOLD_READ_SLACK_MS })
    return imageCopy(data)
  }

  /**
   * Name an ANONYMOUS image, making it permanent (`PATCH /images/{id}`).
   * Promotion only: an image that already has a name answers 409 — renaming a
   * named image is not offered (sandboxes reference images by id, so a rename
   * would silently relabel every sandbox created from it). A name that already
   * exists throws `ImageNameTakenError`; a reserved prefix (`img_`, `snap_`,
   * `sbx_`, `vol_`, `fn_`) throws `ImageNameReservedError`.
   *
   * The image is then read again by the id the promotion answered with, so
   * the result reports the image's current state (its regions included), as
   * `get()` does. The name is applied once the promotion succeeds; a failed
   * read afterwards throws its error.
   */
  public async promote(imageId: string, name: string): Promise<Image> {
    const path = `/images/${pathSegment(imageId, 'imageId')}`
    const promotedName: unknown = name
    if (typeof promotedName !== 'string' || isBlank(promotedName)) throw badRequest('name must be a non-empty string')
    const { data: patched } = await this.http.patch<api.ImageListItem>(path, { name } satisfies api.PromoteImageRequest)
    // Checked before the read: the PATCH answer must be an image whose id can
    // be a path id. By id: the caller's value may be a name (even 'search',
    // which get() refuses).
    acknowledgedId(patched, 'image')
    const promoted = new Image(INTERNAL, patched)
    const { data } = await this.http.get<api.ImageListItem>(`/images/${strictUriEncode(promoted.id)}`)
    return new Image(INTERNAL, data)
  }

  /**
   * Delete an image by id or name. While the only sandboxes still using it
   * are being deleted, the API refuses with 409 `SANDBOX_TRANSITION_IN_PROGRESS`,
   * which this method retries for up to 30 seconds (honouring its retry hint),
   * or, on an API that does not send that code for deletes yet, a plain
   * `CONFLICT`. A plain `CONFLICT`, which is also the answer while a live
   * sandbox still uses the image, throws `ConflictError` at once; right after
   * deleting a sandbox, retry it after a moment.
   */
  public async delete(imageId: string): Promise<void> {
    const path = `/images/${pathSegment(imageId, 'imageId')}`
    await retrySandboxTransition(() => this.http.delete(path), { ensureOpen: ensureOpenOf(this.http), closed: closedSignalOf(this.http) })
  }
}

export { Snapshot }
