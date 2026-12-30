/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ClientTimeoutError, ConnectionError, DaytonaError, ImageBuildTimeoutError, NotFoundError, QueueTimeoutError, SandboxCreateConnectionError, SandboxCreateRequestTimeoutError, SandboxTerminalStateError, TransferCancelledError } from './errors/DaytonaError.js'
import { sandboxState, sleep } from './http.js'
import { eventDestinationFromHeaders } from './events.js'
import { createdLifecyclePolicy, scopedProxyToolboxUrl } from './Sandbox.js'
import { usablePathId } from './pathSegment.js'
import type { Sandbox, SandboxConnectOptionsFromCreate } from './Sandbox.js'
import { artifactRefOf, imageOptionsBody, isImageBuilder } from './Image.js'
import type { Image, ImageBuilder } from './Image.js'
import { imageFailedError } from './Images.js'
import type { ImagesService } from './Images.js'
import { MAX_TIMER_DELAY_MS, assertKnownOptions, badRequest, optionalSeconds, waitDeadline } from './options.js'
import { assertCreateNestedOptions, BUILD_CREATE_KEYS, withoutNullOptions } from './clientOptionKeys.js'
import { createRegion, createWaitSeconds, MAX_WIRE_WAIT_SECONDS, rejectV0Target } from './clientCreateOptions.js'
import { linuxCreateRequest } from './clientCreateRequests.js'
import { isRfc3339 } from './rfc3339.js'
import { createIdempotencyKey } from './clientCreateNames.js'
import type { PreparedSandboxCreate } from './clientCreateRequests.js'
import type { SandboxClientContext } from './clientSandboxes.js'
import type { CreateFromBuildOptions, CreateSandboxOptions, CreateSandboxResponse } from './types.js'
import { WAIT_READ_SLACK_MS } from './ProcessWire.js'
import { SandboxCapacityBudget } from './sandboxCapacityRetry.js'
import { desktopBody } from './desktop.js'
import type { DesktopBody } from './desktop.js'
import type { SandboxState } from './types.js'

/** The `error` of a create the server failed because it was never placed before its `create_timeout_at`. */
const CREATE_QUEUE_TIMED_OUT = 'queue_timed_out'

/** The error a create that ended in a terminal state throws: `QueueTimeoutError` for one never placed in time. */
function createTerminalError(sandboxId: string, state: SandboxState, rawState: string | undefined, reason: string | undefined, timeoutAt: string | undefined): SandboxTerminalStateError {
  if (rawState === 'failed' && reason === CREATE_QUEUE_TIMED_OUT) {
    return new QueueTimeoutError(sandboxId, state, { rawState, reason, operation: 'create', timeoutAt: timeoutAt !== undefined && isRfc3339(timeoutAt) ? timeoutAt : undefined })
  }
  return new SandboxTerminalStateError(sandboxId, state, { rawState, reason, operation: 'create' })
}

/** @internal */
export async function createSandbox(context: SandboxClientContext, request: PreparedSandboxCreate): Promise<Sandbox> {
  const { path, body, metadata } = request
  const wait = metadata.waitSeconds
  const budget = new SandboxCapacityBudget(wait, 'create')
  const region = typeof body.region_id === 'string' ? body.region_id : undefined
  // Only name-derived keys await hashing; explicit/random keys post immediately.
  const key = createIdempotencyKey(body)
  const idempotencyKey = typeof key === 'string' ? key : await key
  // The key travels as the `Idempotency-Key` header only, as the Python and
  // Go SDKs send it (the API reads the header first).
  const wireBody: Record<string, unknown> = { ...body }
  delete wireBody.idempotency_key
  // Keep the hold identical on retries, even if a late attempt overruns by one server hold.
  // The create response first associates the sandbox id with its regional
  // API endpoint for the events hub.
  let createdEventDestination: string | undefined
  // A create that asks the server to hold is a long poll: the hold plus read
  // slack is never cut by a shorter request timeout. No limit (0) stays no
  // limit; a create with waitSeconds 0 is an ordinary request.
  const rootMs = context.api.defaults.timeout
  // A wait above the timer maximum is no limit: no client deadline on the POST either.
  const unbounded = wait > MAX_WIRE_WAIT_SECONDS
  const holdTimeout = wait <= 0 || typeof rootMs !== 'number' || rootMs <= 0 ? undefined
    : unbounded ? 0 : Math.max(rootMs, wait * 1000 + WAIT_READ_SLACK_MS)
  const created = await budget.submit(context.api, () => context.api.post<CreateSandboxResponse>(path, wireBody, {
    ...(holdTimeout === undefined ? {} : { timeout: holdTimeout }),
    headers: { 'Idempotency-Key': idempotencyKey, ...(region ? { 'x-daytona-region': region } : {}), ...(metadata.deprecated ? { 'X-Daytona-Deprecated': metadata.deprecated } : {}) },
  })).then((response) => {
    createdEventDestination = eventDestinationFromHeaders(response.headers) || undefined
    return response.data
  }).catch((error: unknown) => {
    if (error instanceof ConnectionError) throw new SandboxCreateConnectionError(idempotencyKey, error.message, { cause: error })
    if (error instanceof ClientTimeoutError) throw new SandboxCreateRequestTimeoutError(idempotencyKey, { cause: error })
    throw error
  })
  if (typeof created !== 'object' || created === null || !usablePathId(created.id)) {
    // The contract requires the new sandbox's id (one no request path can
    // carry is none); nothing can follow without it.
    throw badRequest('sandbox create response is missing the sandbox id')
  }
  // The sandbox exists once its id came back: a missing or non-string status
  // reads as `unknown`, never an error (as `wait_cap_seconds`).
  // Every other field is read the same way: a missing or mistyped one is
  // absent, as in Python.
  const text = (from: unknown, key: string): string | undefined => {
    const value: unknown = typeof from === 'object' && from !== null ? Reflect.get(from, key) : undefined
    return typeof value === 'string' ? value : undefined
  }
  const status = text(created, 'status')
  const state = sandboxState(status)
  if (state === 'error' || state === 'destroying' || state === 'destroyed') {
    throw createTerminalError(created.id, state, status, text(created, 'error'), text(created, 'create_timeout_at'))
  }
  // A token that could not be sent as a header, or an expiry that is not a
  // timestamp, is absent (the handle mints its own, or uses the token until a
  // 401), never an error: the sandbox exists. As in Python.
  const token = text(created, 'access_token')
  const expiry = text(created, 'access_token_expires_at')
  // A create token is refreshable, unlike a caller-supplied one.
  const connectOptions: SandboxConnectOptionsFromCreate = {
    accessToken: token !== undefined && isSendableToken(token) ? token : undefined,
    accessTokenFromCreate: true,
    accessTokenExpiresAt: expiry !== undefined && isRfc3339(expiry) ? expiry : undefined,
    autoDelete: metadata.autoDelete,
  }
  // The handle holds only what the response carries, plus an `img_` / `snap_`
  // id the caller passed (a name is never an id), the class the create route
  // fixes (none for a GPU create, whose class can depend on the GPU type), and
  // requested persistence when the response omits it (false for a GPU create),
  // and the requested kvm (the create response has no such field).
  // A partial DTO would mark absent fields known.
  const booted: unknown = Reflect.get(created, 'image')
  const bootedId = text(booted, 'id')
  const persistent: unknown = Reflect.get(created, 'persistent')
  const sandbox = context.buildSandbox({
    sandboxId: created.id,
    toolboxProxyUrl: scopedProxyToolboxUrl(text(created, 'toolbox_proxy_url'), created.id),
    name: text(created, 'name'),
    rawState: status,
    state,
    // The region the sandbox reports, as a read returns it; a response
    // without one keeps the requested region, else the id's tag. Requests
    // still follow the id, and event sockets the id's region tag; only an
    // id without a tag keys its event socket on this value.
    region: text(created, 'region_id') || region,
    image: bootedId !== undefined && bootedId !== ''
      ? artifactRefOf({ id: bootedId, name: text(booted, 'name') })
      : metadata.image?.startsWith('img_') ? { id: metadata.image } : undefined,
    snapshot: metadata.snapshot?.startsWith('snap_') ? { id: metadata.snapshot } : undefined,
    sandboxClass: metadata.sandboxClass,
    rawSandboxClass: metadata.sandboxClass,
    persistent: typeof persistent === 'boolean' ? persistent : metadata.persistent,
    kvm: metadata.kvm,
    reservationId: text(created, 'reservation_id'),
    // The lifecycle policy as of the create response.
    lifecyclePolicy: createdLifecyclePolicy(created.id, created.lifecycle_policy),
  }, connectOptions)
  sandbox.learnEventDestination(createdEventDestination)
  const waitCap = typeof created.wait_cap_seconds === 'number' && Number.isFinite(created.wait_cap_seconds) ? Math.max(0, created.wait_cap_seconds) : 0
  if (wait === 0 || sandbox.state === 'started') return sandbox
  // No limit stays no limit (0) after the server's hold.
  const remainingWait = unbounded ? 0 : Math.max(0, budget.remainingSeconds() - waitCap)
  if (remainingWait <= 0 && !unbounded) return sandbox
  try {
    await sandbox.waitUntilCreated(remainingWait)
    return sandbox
  } catch (error) {
    if (error instanceof SandboxTerminalStateError) {
      throw createTerminalError(sandbox.id, error.state, error.rawState, error.reason, text(created, 'create_timeout_at'))
    }
    if (error instanceof NotFoundError) throw new SandboxTerminalStateError(sandbox.id, 'destroyed', { reason: sandbox.error || text(created, 'error'), operation: 'create' })
    if (error instanceof DaytonaError && !(error instanceof TransferCancelledError)) return sandbox
    throw error
  }
}

/** Whether a token can be sent as a bearer header: non-empty printable ASCII with no leading or trailing space. */
function isSendableToken(token: string): boolean {
  return /^[\x21-\x7e](?:[\x20-\x7e]*[\x21-\x7e])?$/.test(token)
}

/** @internal */
export async function buildSandboxImage(images: ImagesService, builder: ImageBuilder, options: CreateFromBuildOptions): Promise<{ readonly image: Image; readonly createOptions: CreateSandboxOptions; readonly desktop: DesktopBody | undefined }> {
  if (!isImageBuilder(builder)) throw badRequest('createFromBuild expects an ImageBuilder')
  rejectV0Target(options)
  assertKnownOptions('CreateFromBuildOptions', options, BUILD_CREATE_KEYS, { timeout: 'buildTimeoutSeconds' })
  // A copy read through prototypes and getters: the rest spread below keeps inherited options.
  options = withoutNullOptions(options, BUILD_CREATE_KEYS, 'Resources')
  assertCreateNestedOptions(options)
  const region = createRegion(options)
  createWaitSeconds(options.waitSeconds)
  const { buildTimeoutSeconds, idleExpirySeconds, desktop: givenDesktop, ...createOptions } = options
  // The desktop is read once, from the copy above, before the build: what is
  // checked is what the create sends.
  const desktop = desktopBody(givenDesktop)
  // withoutNullOptions left a `null` out: Python's `None`, no build bound.
  const budget = optionalSeconds('buildTimeoutSeconds', buildTimeoutSeconds)
  // Every create option is validated before the (billed) build: a caller
  // error must not cost a build first. The image id is not known yet.
  linuxCreateRequest('img_pending', createOptions, desktop)
  if (createOptions.createTimeoutSeconds === 0) throw badRequest('createTimeoutSeconds must not be 0')
  // The name-derived key too (it can need Web Crypto), as Python resolves it before the build.
  await createIdempotencyKey({ name: createOptions.name, idempotency_key: createOptions.idempotencyKey })
  // The options the build takes are checked before the (billed) build too.
  imageOptionsBody({ region, idleExpirySeconds, cpuArch: options.cpuArch })
  const image = await images.build(builder, { builderSandbox: { region }, idleExpirySeconds, cpuArch: options.cpuArch })
  const startedAt = performance.now()
  // Omitted, 0, or above the timer maximum (about 24.8 days): no deadline.
  const deadline = waitDeadline(budget)
  const createBudget = createOptions.createTimeoutSeconds
  const queueBudget = createBudget !== undefined && createBudget > 0 && 'dockerfile' in builder.toRequestSource() ? createBudget : undefined
  const readyImage = await waitForBuiltImage(images, image, { deadline, startedAt, queueBudget })
  if (queueBudget !== undefined) {
    const queueWait = Math.max(0, (performance.now() - startedAt) / 1000 - (readyImage.lastBuild?.durationSeconds ?? 0))
    const remaining = Math.floor(queueBudget - queueWait)
    if (remaining < 1) throw new ImageBuildTimeoutError(`createTimeoutSeconds (${queueBudget} s) ran out while the image build waited to start; no sandbox was created`, { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', imageId: readyImage.id })
    return { image: readyImage, createOptions: { ...createOptions, createTimeoutSeconds: remaining }, desktop }
  }
  return { image: readyImage, createOptions, desktop }
}

/** The build budget ran out; the server keeps building, and the id lets the caller follow, wait on or delete the image. */
function buildTimedOut(imageId: string, cause?: unknown): ImageBuildTimeoutError {
  return new ImageBuildTimeoutError('image build did not finish before timeout', { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', imageId, cause })
}

function buildQueueTimedOut(imageId: string, budget: number, cause?: unknown): ImageBuildTimeoutError {
  return new ImageBuildTimeoutError(`image build did not start within createTimeoutSeconds (${budget} s); no sandbox was created`, { statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', imageId, cause })
}

/** A wait budget above the timer maximum: repeat holds without a deadline. */
const UNBOUNDED_WAIT_SECONDS = MAX_TIMER_DELAY_MS / 1000 + 1

interface BuildWaitBudget {
  readonly deadline: number | undefined
  readonly startedAt: number
  readonly queueBudget: number | undefined
}

function awaitsBuilder(image: Image): boolean {
  return image.status === 'queued' || image.status === 'pending'
}

async function waitForBuiltImage(images: ImagesService, initial: Image, budget: BuildWaitBudget): Promise<Image> {
  const { deadline, startedAt, queueBudget } = budget
  const observer = queueBudget === undefined ? undefined : images.createBuildObserver()
  let image = initial
  // `queued` (waiting for a builder slot) and `pending` (handed to the build
  // queue) are both before the build starts.
  let awaitingBuilder = awaitsBuilder(image)
  for (;;) {
    if (image.status === 'ready') return image
    if (image.status === 'failed' || image.status === 'error') throw imageFailedError(image, true)
    // Without a build budget, holds repeat without a deadline (a value above
    // the timer maximum), retrying transient reads, never the single hold a
    // zero budget makes.
    const buildRemaining = deadline === undefined ? Infinity : (deadline - Date.now()) / 1000
    const queueRemaining = awaitingBuilder && queueBudget !== undefined ? queueBudget - (performance.now() - startedAt) / 1000 : Infinity
    const queueOwnsDeadline = queueRemaining < buildRemaining
    const remaining = Math.min(buildRemaining, queueRemaining)
    if (remaining <= 0) {
      if (queueOwnsDeadline && queueBudget !== undefined) throw buildQueueTimedOut(image.id, queueBudget, observer?.retry.lastError)
      throw buildTimedOut(image.id, observer?.retry.lastError)
    }
    const remainingTimeout = remaining === Infinity ? UNBOUNDED_WAIT_SECONDS : remaining
    try {
      const started = Date.now()
      image = observer === undefined
        ? await images.get(image.id, { wait: 'ready', timeoutSeconds: remainingTimeout })
        : await observer.get(image.id, remainingTimeout)
      // A later pending report may lag a build whose start we already observed.
      awaitingBuilder &&= awaitsBuilder(image)
      if (image.status === 'ready' || image.status === 'failed' || image.status === 'error') continue
      const queuePause = awaitingBuilder && queueBudget !== undefined ? queueBudget * 1000 - (performance.now() - startedAt) : Infinity
      const pause = Math.min(1000 - (Date.now() - started), deadline === undefined ? Infinity : deadline - Date.now(), queuePause)
      if (pause > 0) await sleep(pause)
    } catch (error) {
      // Only the client's own deadline is the build timeout; a server 408 keeps its source, as in Python.
      // The artifact wait's own timeout (not a client read timer) is always this
      // deadline running out: the wait shares it.
      const waitRanOut = !(error instanceof ClientTimeoutError) || (queueOwnsDeadline && queueBudget !== undefined ? performance.now() - startedAt >= queueBudget * 1000 : deadline !== undefined && Date.now() >= deadline)
      if (error instanceof DaytonaError && error.source === 'SDK' && error.code === 'REQUEST_TIMEOUT' && remaining !== Infinity && waitRanOut) {
        if (queueOwnsDeadline && queueBudget !== undefined) throw buildQueueTimedOut(image.id, queueBudget, error)
        throw buildTimedOut(image.id, error)
      }
      throw error
    }
  }
}
