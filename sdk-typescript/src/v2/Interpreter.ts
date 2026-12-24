/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { ProcessHandle, TIMED_OUT_LOG_PAGE_LIMIT, collectLogPages, startProcess } from './Process.js'
import { HttpTransport, runtimeUniqueId } from './http.js'
import type {
  InterpreterContextJSON,
  InterpreterContextOptions,
  InterpreterContextReference,
  InterpreterContextRunOptions,
  InterpreterError,
  InterpreterOutput,
  InterpreterResult,
  InterpreterRunOptions,
  WaitResult,
} from './types.js'
import type * as toolbox from './gen/toolbox-types.js'
import { DaytonaError, KernelUnavailableError, SessionEndedError, UnsupportedOperationError, createDaytonaError } from './errors/DaytonaError.js'
import { interpreterCode, interpreterLanguage, secondsToMs } from './ProcessWire.js'
import { envelopeList, interpreterSessionFromWire, malformedResponse } from './toolboxModels.js'
import { assertInternal, INTERNAL } from './internal.js'
import { identityText, inspectAsString } from '../diagnostics.js'
import type { Internal } from './internal.js'
import { assertKnownOptions, badRequest, optionKeys } from './options.js'
import { deepFrozen } from './frozen.js'
import { pathSegment } from './pathSegment.js'
import { nestedDeeperThan } from './jsonDepth.js'
import { RICH_CHANNELS, RichFrameJoiner, warnDroppedPayload } from './richFrames.js'
import { abortAware, callSignal, cancelledError, throwIfAborted } from './abort.js'

const RUN_OPTION_KEYS = optionKeys<InterpreterRunOptions>()({
  language: true, context: true, isolated: true, cwd: true, env: true, timeoutSeconds: true, signal: true,
})
const CONTEXT_RUN_OPTION_KEYS = optionKeys<InterpreterContextRunOptions>()({ cwd: true, timeoutSeconds: true, signal: true })
const CONTEXT_OPTION_KEYS = optionKeys<InterpreterContextOptions>()({ language: true, contextId: true, cwd: true, env: true })
/** `/sessions` also lists the legacy shell kernel, which is not an interpreter context. */
const SHELL_SESSION_KERNEL = 'shell'

/**
 * How long the SDK waits for a code execution to stop after interrupting it:
 * longer than the sandbox's own 10 s grace before it kills a TypeScript or
 * JavaScript kernel that ignores the interrupt, so the caller gets that
 * `signaled` result rather than a `timed_out` one. The sandbox ends the run
 * only once the killed kernel is reaped, which usually takes a second or two
 * but is bounded only at about 12 s more, so a stalled reap can still outlast
 * this wait and the run is then reported `timed_out`.
 */
const INTERRUPT_GRACE_MS = 15_000
/** How long an interrupt the sandbox refuses (an older sandbox, before the execution reached its kernel) keeps being retried. */
const INTERRUPT_RETRY_WINDOW_MS = 10_000
const INTERRUPT_RETRY_MS = 250
/**
 * The setup line of a run the sandbox ended `failed` because its context had
 * ended: queued in an explicit context whose kernel exited, or that was
 * deleted. The sandbox reports no error code for such a run, only this line.
 */
const CONTEXT_ENDED_LINE = /^code run failed: (?:interpreter context .+ has ended: |session .+ was deleted)/
/**
 * The setup line of a run the sandbox ended `failed` because its `cwd` or
 * `env` differed from its context's, found once a concurrent run had created
 * the language's shared context.
 */
const FIXED_BY_CONTEXT_LINE = /^code run failed: (?:cwd|env) on code executions is fixed when /

type InterpreterTask<T> = (timeout: number | undefined) => Promise<T>

type QueueWaiter = {
  active: boolean
  start: () => void
  timer?: ReturnType<typeof setTimeout>
  onAbort?: () => void
}

class ContextExecutionQueue {
  private readonly waiters: QueueWaiter[] = []
  private running = false
  private closing = false
  private onDrained: (() => void) | undefined

  private hasActiveWaiters(): boolean {
    return this.waiters.some((waiter) => waiter.active)
  }

  private maybeEvict(): void {
    if (this.running || !this.closing || this.hasActiveWaiters()) return
    const onDrained = this.onDrained
    this.onDrained = undefined
    onDrained?.()
  }

  public requestEviction(onDrained: () => void): boolean {
    this.closing = true
    this.onDrained = onDrained
    return !this.running && !this.hasActiveWaiters()
  }

  private removeWaiter(waiter: QueueWaiter): void {
    const index = this.waiters.indexOf(waiter)
    if (index >= 0) this.waiters.splice(index, 1)
  }

  private async acquire(deadline: number | undefined, signal: AbortSignal | undefined): Promise<boolean> {
    if (!this.running && this.waiters.length === 0) {
      this.running = true
      return true
    }
    return new Promise((resolve, reject) => {
      const waiter: QueueWaiter = {
        active: true,
        start: () => {
          if (!waiter.active) return
          waiter.active = false
          if (waiter.timer) clearTimeout(waiter.timer)
          if (waiter.onAbort) signal?.removeEventListener('abort', waiter.onAbort)
          this.running = true
          resolve(true)
        },
      }
      this.waiters.push(waiter)
      if (signal !== undefined) {
        // An aborted run leaves the queue without ever running.
        waiter.onAbort = () => {
          if (!waiter.active) return
          waiter.active = false
          if (waiter.timer) clearTimeout(waiter.timer)
          this.removeWaiter(waiter)
          this.maybeEvict()
          reject(cancelledError(signal, 'interpreter run'))
        }
        signal.addEventListener('abort', waiter.onAbort, { once: true })
      }
      if (deadline === undefined) return
      const remaining = deadline - Date.now()
      if (remaining <= 0) {
        waiter.active = false
        if (waiter.onAbort) signal?.removeEventListener('abort', waiter.onAbort)
        this.removeWaiter(waiter)
        this.maybeEvict()
        resolve(false)
        return
      }
      waiter.timer = setTimeout(() => {
        if (!waiter.active) return
        waiter.active = false
        if (waiter.onAbort) signal?.removeEventListener('abort', waiter.onAbort)
        this.removeWaiter(waiter)
        this.maybeEvict()
        resolve(false)
      }, remaining)
    })
  }

  private release(): void {
    this.running = false
    for (;;) {
      const next = this.waiters.shift()
      if (!next) {
        this.maybeEvict()
        return
      }
      if (!next.active) continue
      next.start()
      return
    }
  }

  public async run<T>(timeout: number | undefined, task: InterpreterTask<T>, onTimeout: () => T, signal?: AbortSignal): Promise<T> {
    const deadline = queueDeadline(timeout)
    if (deadline !== undefined && Date.now() >= deadline) return onTimeout()
    const acquired = await this.acquire(deadline, signal)
    if (!acquired) return onTimeout()
    try {
      const remaining = deadline === undefined ? undefined : Math.max(0, deadline - Date.now())
      if (remaining !== undefined && remaining <= 0) return onTimeout()
      return await task(remaining)
    } finally {
      this.release()
    }
  }
}

function isolatedContextId(language: string): string {
  return runtimeUniqueId(`isolated-${language}`)
}

function implicitContextId(language: string): string {
  return `code-${language}`
}

function queueDeadline(timeoutMs: number | undefined): number | undefined {
  if (timeoutMs === undefined || timeoutMs === 0) return undefined
  return Date.now() + timeoutMs
}

/**
 * HTTP budget for a setup request (context creation, the code POST) of a run
 * with caller budget `timeoutMs`: an explicit `0` is unbounded, omitted keeps
 * the client's request timeout, a positive budget bounds it.
 */
function setupConfig(timeoutMs: number | undefined, remainingMs: number | undefined): { readonly timeout: number } | undefined {
  if (timeoutMs === 0) return { timeout: 0 }
  if (remainingMs === undefined) return undefined
  return { timeout: Math.max(1, remainingMs) }
}

/** A setup request's config with the caller's signal; unchanged without one. */
function withSignal(config: { readonly timeout: number } | undefined, signal: AbortSignal | undefined): { readonly timeout?: number; readonly signal?: AbortSignal } | undefined {
  return signal === undefined ? config : { ...config, signal }
}

function isSessionNotFoundError(error: unknown): error is DaytonaError {
  return error instanceof DaytonaError && error.code === 'SESSION_NOT_FOUND'
}

function isJsonRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

function contextIdentity(context: InterpreterContextReference | InterpreterContextJSON): InterpreterContextJSON {
  if (!isJsonRecord(context)
    || typeof context.sandboxId !== 'string'
    || typeof context.contextId !== 'string'
    || typeof context.language !== 'string') {
    throw badRequest('interpreter context identity needs string sandboxId, contextId and language')
  }
  return { sandboxId: context.sandboxId, contextId: context.contextId, language: context.language }
}

function checkContextLanguage(language: string | undefined, contextLanguage: string): void {
  if (language !== undefined && language !== contextLanguage) {
    throw badRequest(`language '${language}' does not match the context's language '${contextLanguage}'`)
  }
}

function assertContextBelongsToSandbox(
  context: InterpreterContextReference | InterpreterContextJSON,
  sandboxId: string,
): InterpreterContextJSON {
  const identity = contextIdentity(context)
  if (identity.sandboxId !== sandboxId) throw badRequest('interpreter context belongs to a different sandbox')
  return identity
}

/** Caller budget (ms) left after `startedAt`; `undefined`/`0` keep their meaning. */
function remainingBudgetMs(timeoutMs: number | undefined, startedAt: number): number | undefined {
  if (timeoutMs === undefined || timeoutMs === 0) return timeoutMs
  return timeoutMs - (Date.now() - startedAt)
}

function waitMs(handle: ProcessHandle, timeoutMs: number | undefined, signal: AbortSignal | undefined): Promise<WaitResult> {
  return handle.wait(timeoutMs === undefined ? { signal } : { timeoutSeconds: timeoutMs / 1000, signal })
}

async function waitOrInterrupt(
  handle: ProcessHandle,
  timeout: number | undefined,
  callerDeadline: number | undefined,
  signal: AbortSignal | undefined,
): Promise<WaitResult> {
  // A caller budget that startProcess already exhausted must EXPIRE here, not
  // become `timeoutMs=0` (= wait until terminal) in the request.
  const result: WaitResult = callerDeadline !== undefined && timeout !== undefined && timeout <= 0
    ? { reason: 'timed_out' }
    : await waitMs(handle, timeout, signal)
  // A `timed_out` result with an exit code is the code's own deadline (the
  // process has ended): nothing to interrupt, as in the Python SDK.
  if (result.reason !== 'timed_out' || result.exitCode !== undefined) return result
  // Past the budget: interrupt the kernel (^C semantics). Whatever terminal
  // result reported by the API is returned as-is, even
  // when it lands after the caller's deadline — same as the Python SDK.
  const interruptDeadline = Date.now() + INTERRUPT_RETRY_WINDOW_MS
  let interrupted = false
  while (!interrupted && Date.now() < interruptDeadline) {
    throwIfAborted(signal, 'interpreter run')
    try {
      await handle.kill({ signal: 'INT' })
      interrupted = true
    } catch (error) {
      if (error instanceof DaytonaError && error.code === 'PROCESS_TERMINAL') {
        return await waitMs(handle, INTERRUPT_GRACE_MS, signal)
      }
      if (!(error instanceof DaytonaError && error.code === 'UNSUPPORTED_OPERATION')) throw error
      const wait = await waitMs(handle, INTERRUPT_RETRY_MS, signal)
      if (wait.reason !== 'timed_out') return wait
    }
  }
  if (!interrupted) return result
  return await waitMs(handle, INTERRUPT_GRACE_MS, signal)
}

async function collectResult(
  handle: ProcessHandle,
  timeout: number | undefined,
  callerDeadline: number | undefined,
  signal: AbortSignal | undefined,
): Promise<InterpreterResult> {
  const result = await waitOrInterrupt(handle, timeout, callerDeadline, signal)
  const pages = await collectLogPages(handle, result.reason === 'timed_out' ? { maxPages: TIMED_OUT_LOG_PAGE_LIMIT, signal } : { signal })
  const logs = pages.flatMap((page) => page.items)
  if (result.reason === 'failed') {
    throw setupFailure(handle.id, logs.filter((frame) => frame.channel === 'setup').map((frame) => frame.data).join(''))
  }
  const stdout = logs.filter((frame) => frame.channel === 'stdout').map((frame) => frame.data).join('')
  const stderr = logs.filter((frame) => frame.channel === 'stderr').map((frame) => frame.data).join('')
  const outputs: InterpreterOutput[] = []
  let error: InterpreterError | undefined
  const joiner = new RichFrameJoiner()
  // Retention removed the log's head: its first frames may be the tail of a
  // payload. (A later page cannot follow a gap: reading past an evicted
  // cursor fails instead.)
  if (pages[0]?.truncatedHead === true) joiner.gap()
  const payloads = logs.flatMap((frame) => RICH_CHANNELS.has(frame.channel) ? joiner.push(frame.channel, frame.data) : [])
  for (const [channel, payload, dropped] of [...payloads, ...joiner.flush()]) {
    if (dropped) {
      warnDroppedPayload(channel, payload, handle.id)
      continue
    }
    const parsed = parseJsonRecord(payload, channel === 'error' ? 'interpreter error' : 'interpreter output')
    const output = parsed === undefined || channel === 'error' ? undefined : interpreterOutputFrom(parsed, channel === 'execute_result')
    if (parsed !== undefined && channel === 'error') error = interpreterErrorFrom(parsed)
    else if (output !== undefined) outputs.push(output)
    else warnDroppedPayload(channel, payload, handle.id)
  }
  return deepFrozen({
    process: { ...result, processId: handle.id },
    results: outputs,
    logs: { stdout, stderr },
    ...(error === undefined ? {} : { error }),
  })
}

/**
 * A code run that ended `failed`: the code did not run. Its `setup` channel
 * carries the reason (as Python's `_setup_failure`): its context had ended
 * (`SESSION_ENDED`); its `cwd` or `env` differed from the context's
 * (`UNSUPPORTED_OPERATION`); or the sandbox could not provision, start or
 * reach the kernel (`KERNEL_UNAVAILABLE`).
 */
function setupFailure(processId: string, setup: string): KernelUnavailableError | SessionEndedError | UnsupportedOperationError {
  const diagnostic = setup.trim() || 'the sandbox reported no setup diagnostic'
  const message = `the interpreter did not run the code (process ${processId}): ${diagnostic}`
  const lines = setup.split(/\r?\n/).map((line) => line.trim())
  if (lines.some((line) => CONTEXT_ENDED_LINE.test(line))) {
    return new SessionEndedError(message, { statusCode: 410, code: 'SESSION_ENDED', source: 'SDK' })
  }
  if (lines.some((line) => FIXED_BY_CONTEXT_LINE.test(line))) {
    return new UnsupportedOperationError(message, { statusCode: 400, code: 'UNSUPPORTED_OPERATION', source: 'SDK' })
  }
  return new KernelUnavailableError(message, { statusCode: 503, code: 'KERNEL_UNAVAILABLE', source: 'SDK' })
}

function timedOutInterpreterResult(): InterpreterResult {
  return deepFrozen({
    process: { reason: 'timed_out' },
    results: [],
    logs: { stdout: '', stderr: '' },
  })
}

function interpreterOutputFrom(parsed: Record<string, unknown>, isMainResult: boolean): InterpreterOutput | undefined {
  const data = mimeBundle(parsed)
  if (data === undefined) return undefined
  return {
    data,
    isMainResult,
    text: stringMime(data, 'text/plain'),
    html: stringMime(data, 'text/html'),
    png: stringMime(data, 'image/png'),
    svg: stringMime(data, 'image/svg+xml'),
    json: data['application/json'],
  }
}

function interpreterErrorFrom(parsed: Record<string, unknown>): InterpreterError {
  const traceback = Array.isArray(parsed.traceback) ? parsed.traceback.map((line) => String(line)) : []
  return {
    name: String(parsed.ename ?? ''),
    value: String(parsed.evalue ?? ''),
    traceback,
  }
}

/**
 * A rich payload's JSON object, `undefined` for one that is not a JSON object
 * (it is dropped with a warning, as in Python); one nested deeper than
 * `JSON_MAX_DEPTH` is the malformed-response error, as in Python.
 */
function parseJsonRecord(payload: string, description: string): Record<string, unknown> | undefined {
  let parsed: unknown
  try {
    parsed = JSON.parse(payload)
  } catch (error) {
    if (error instanceof SyntaxError) return undefined
    throw error
  }
  if (nestedDeeperThan(parsed)) throw malformedResponse(`${description}: the JSON is nested too deeply`)
  return isJsonRecord(parsed) ? parsed : undefined
}

function mimeBundle(parsed: Record<string, unknown>): Record<string, unknown> | undefined {
  if ('data' in parsed) {
    const rawData = parsed.data
    if (isJsonRecord(rawData)) return rawData
    if (typeof parsed.mime === 'string') return { [parsed.mime]: rawData }
    return undefined
  }
  return parsed
}

function stringMime(data: Record<string, unknown>, mime: string): string | undefined {
  const value = data[mime]
  return typeof value === 'string' ? value : undefined
}

/** Run a context with a caller budget the service already holds in milliseconds (`0` = unbounded). */
function runContext(context: InterpreterContext, code: string, cwd: string | undefined, timeoutMs: number | undefined, signal: AbortSignal | undefined): Promise<InterpreterResult> {
  return context.run(code, {
    ...(cwd === undefined ? {} : { cwd }),
    ...(timeoutMs === undefined ? {} : { timeoutSeconds: timeoutMs / 1000 }),
    ...(signal === undefined ? {} : { signal }),
  })
}

/**
 * An interpreter context: kernel state of its own in one sandbox. Built by
 * the interpreter service (`createContext()`, `connectContext()`,
 * `listContexts()`), never directly. Serialize it with `toJSON()` and
 * reconnect with `interpreter.connectContext()`.
 */
export class InterpreterContext {
  public readonly contextId: string
  public readonly language: string
  public readonly sandboxId: string
  readonly #transport: HttpTransport
  readonly #executionQueue: ContextExecutionQueue
  readonly #onClose: () => Promise<void>

  /** @internal */
  constructor(
    token: Internal,
    transport: HttpTransport,
    sandboxId: string,
    contextId: string,
    language: string,
    executionQueue: ContextExecutionQueue,
    onClose: () => Promise<void>,
  )
  /** Built by the SDK: get it from `sandbox.interpreter.createContext()` or `connectContext()`. */
  constructor(token: Internal, ...init: never[])
  constructor(
    token: Internal,
    transport: HttpTransport,
    sandboxId: string,
    contextId: string,
    language: string,
    executionQueue: ContextExecutionQueue,
    onClose: () => Promise<void>,
  ) {
    assertInternal(token, 'InterpreterContext')
    this.#transport = transport
    this.#executionQueue = executionQueue
    this.#onClose = onClose
    this.sandboxId = sandboxId
    this.contextId = contextId
    this.language = language
  }

  /** The context's JSON-safe identity, for `interpreter.connectContext()`. */
  public toJSON(): InterpreterContextJSON {
    return {
      sandboxId: this.sandboxId,
      contextId: this.contextId,
      language: this.language,
    }
  }

  /**
   * The context's identity, `InterpreterContext(sandboxId='…', contextId='…', language='…')`;
   * `util.inspect()` shows the same.
   */
  public toString(): string {
    return identityText('InterpreterContext', { sandboxId: this.sandboxId, contextId: this.contextId, language: this.language })
  }

  /**
   * Execute code inside this interpreter context. The working directory and
   * environment variables are set when the context is created: `cwd` cannot
   * change the directory (omit it, or pass the context's own directory; a
   * different one throws `UnsupportedOperationError` (400) and the code does
   * not run). If the context vanished, the typed SESSION_NOT_FOUND error
   * surfaces unchanged, and once its kernel exited (the run that was
   * executing ends with `process.reason === 'lost'`) every later run throws
   * `SessionEndedError` (SESSION_ENDED, 410) until the context is deleted and
   * created again, so the caller can recreate the context and decide what
   * code, if any, is safe to rerun. A run the sandbox ended before the code
   * reached a kernel throws `KernelUnavailableError`, or `SessionEndedError`
   * when the context ended while the run waited, as
   * {@link InterpreterService.run} describes.
   */
  public async run(code: string, options: InterpreterContextRunOptions = {}): Promise<InterpreterResult> {
    assertKnownOptions('InterpreterContextRunOptions', options, CONTEXT_RUN_OPTION_KEYS)
    interpreterCode(code)
    const timeoutMs = secondsToMs('timeoutSeconds', options.timeoutSeconds)
    const signal = callSignal(options.signal)
    throwIfAborted(signal, 'interpreter run')
    try {
      return await this.#runMs(code, options.cwd, timeoutMs, signal)
    } catch (error) {
      throw abortAware(error, signal, 'interpreter run')
    }
  }

  /** Run with a caller budget in milliseconds (`0` = unbounded). */
  async #runMs(code: string, cwd: string | undefined, timeoutMs: number | undefined, signal: AbortSignal | undefined): Promise<InterpreterResult> {
    return this.#executionQueue.run(
      timeoutMs,
      async (remainingTimeout) => {
        const deadline = remainingTimeout === undefined ? undefined : Date.now() + remainingTimeout
        const handle = await startProcess(this.#transport, this.sandboxId, {
          code,
          kind: 'code',
          language: this.language,
          sessionId: this.contextId,
          cwd,
          keepLogs: 'on_exit_ttl',
        }, withSignal(setupConfig(timeoutMs, remainingTimeout), signal))
        const timeoutAfterStart = deadline === undefined ? undefined : Math.max(0, deadline - Date.now())
        return collectResult(handle, timeoutAfterStart, deadline, signal)
      },
      timedOutInterpreterResult,
      signal,
    )
  }

  /** Delete this context and its kernel state. */
  public async close(): Promise<void> {
    await this.#onClose()
  }

  /** Deletes the context on `await using` scope exit, exactly as `close()` does. */
  public async [Symbol.asyncDispose](): Promise<void> {
    await this.close()
  }
}
inspectAsString(InterpreterContext.prototype)

/** Sandbox interpreter namespace (`sandbox.interpreter`): run code in language kernels. */
export class InterpreterService {
  private readonly contextQueues = new Map<string, ContextExecutionQueue>()
  private readonly transport: HttpTransport
  private readonly sandboxId: string

  /** @internal */
  constructor(token: Internal, transport: HttpTransport, sandboxId: string)
  /** Built by the SDK: get it from `sandbox.interpreter`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: HttpTransport, sandboxId: string) {
    assertInternal(token, 'InterpreterService')
    this.transport = transport
    this.sandboxId = sandboxId
  }

  private queueFor(sessionId: string): ContextExecutionQueue {
    const existing = this.contextQueues.get(sessionId)
    if (existing) return existing
    const queue = new ContextExecutionQueue()
    this.contextQueues.set(sessionId, queue)
    return queue
  }

  private removeQueueIfSame(sessionId: string, queue: ContextExecutionQueue): void {
    if (this.contextQueues.get(sessionId) === queue) this.contextQueues.delete(sessionId)
  }

  private evictQueueWhenDrained(sessionId: string, queue: ContextExecutionQueue | undefined): void {
    if (queue === undefined) return
    if (queue.requestEviction(() => this.removeQueueIfSame(sessionId, queue))) {
      this.removeQueueIfSame(sessionId, queue)
    }
  }

  private async deleteContextQueue(
    sessionId: string,
    queue: ContextExecutionQueue | undefined,
    ignoreMissing: boolean,
  ): Promise<void> {
    try {
      await this.transport.delete<void>(`/sessions/${pathSegment(sessionId, 'interpreter context id')}`)
    } catch (error) {
      if (isSessionNotFoundError(error)) {
        this.evictQueueWhenDrained(sessionId, queue)
        if (ignoreMissing) return
      }
      throw error
    }
    this.evictQueueWhenDrained(sessionId, queue)
  }

  private async deleteContextBestEffort(sessionId: string, queue: ContextExecutionQueue): Promise<void> {
    try {
      await this.deleteContextQueue(sessionId, queue, true)
    } catch (error) {
      if (!(error instanceof DaytonaError)) throw error
    }
  }

  private bindContext(contextId: string, language: string): InterpreterContext {
    // Every context identity round-trips through toJSON(): a non-string id or
    // language would be written in a shape neither SDK reads back.
    if (typeof contextId !== 'string' || contextId === '') throw badRequest('interpreter context id must be a non-empty string')
    // Closing deletes the context through its path id, so one that could not
    // be closed (blank, `.`/`..`, a surrogate) is not bound either.
    pathSegment(contextId, 'interpreter context id')
    if (typeof language !== 'string' || language === '') throw badRequest('interpreter context language must be a non-empty string')
    const queue = this.queueFor(contextId)
    return new InterpreterContext(
      INTERNAL,
      this.transport,
      this.sandboxId,
      contextId,
      language,
      queue,
      () => this.deleteContextQueue(contextId, queue, false),
    )
  }

  /**
   * Create an interpreter context: kernel state of its own. `cwd` and `env`
   * apply to every run in it and are fixed for its life: a run cannot change
   * them. See {@link run} for what the first use of a language installs.
   */
  public async createContext(options: InterpreterContextOptions): Promise<InterpreterContext> {
    assertKnownOptions('InterpreterContextOptions', options, CONTEXT_OPTION_KEYS)
    interpreterLanguage(options.language)
    const session = await this.transport.post<toolbox.SessionDto>('/sessions', {
      id: options.contextId,
      kernel: options.language,
      cwd: options.cwd,
      env: options.env,
    })
    return this.bindContext(interpreterSessionFromWire(session, options.contextId).id, options.language)
  }

  /**
   * Reconnect a context by id (with `language`), handle or `toJSON()` identity, without a request.
   * With a handle or identity, `language` is optional; one that differs from
   * the context's language throws `BadRequestError`.
   */
  public connectContext(context: string | InterpreterContextReference | InterpreterContextJSON, language?: string): InterpreterContext {
    if (language !== undefined && (typeof language !== 'string' || language === '')) {
      throw badRequest('interpreter context language must be a non-empty string')
    }
    if (typeof context === 'object' && context !== null) {
      const identity = assertContextBelongsToSandbox(context, this.sandboxId)
      checkContextLanguage(language, identity.language)
      return this.bindContext(identity.contextId, identity.language)
    }
    if (typeof context !== 'string' || context === '') throw badRequest('interpreter context id must be a non-empty string')
    if (language === undefined) throw badRequest('language is required when reconnecting an interpreter context by id')
    return this.bindContext(context, language)
  }

  public async listContexts(): Promise<InterpreterContext[]> {
    const data = await this.transport.get<toolbox.SessionListResponse>('/sessions')
    return envelopeList(data, 'items', 'session list response', interpreterSessionFromWire)
      .filter((session) => session.kernel !== SHELL_SESSION_KERNEL)
      .map((session) => this.bindContext(session.id, session.kernel))
  }

  public async deleteContext(context: string | InterpreterContextReference | InterpreterContextJSON): Promise<void> {
    const contextId: unknown = typeof context === 'object' && context !== null
      ? assertContextBelongsToSandbox(context, this.sandboxId).contextId
      : context
    if (typeof contextId !== 'string' || contextId === '') throw badRequest('interpreter context id must be a non-empty string')
    await this.deleteContextQueue(contextId, this.contextQueues.get(contextId), false)
  }

  /**
   * Execute code and return the parsed interpreter result. Without `context`
   * (or `isolated`) runs share kernel state per `language` (default
   * `'python'`); `context` selects an interpreter context by handle,
   * `toJSON()` identity or id (an id needs `language`); `isolated: true`
   * runs in a throwaway context.
   * Rehydrated `kind:'code'` process handles can replay logs and wait/kill,
   * but they do not recreate this decomposed result on another worker.
   * A vanished explicit context surfaces the typed SESSION_NOT_FOUND
   * error (`SessionNotFoundError`, 404), and one whose kernel exited throws
   * SESSION_ENDED (`SessionEndedError`, 410) until it is deleted and created
   * again; callers decide whether to recreate the context and what to rerun.
   *
   * A context's working directory is fixed when it is created, like its
   * environment: `cwd` sets it for an isolated run's throwaway context, and
   * for a context-free run only when that run starts the language's shared
   * context (the language's first context-free run). Against a context that already
   * exists, `cwd` must be omitted or name that context's directory: a
   * different one throws `UnsupportedOperationError` (400) and the code does
   * not run. For another directory, create a context with
   * `createContext({ cwd })`.
   *
   * **First run of a language.** The sandbox starts the language's kernel on
   * its first run. In a Linux sandbox, GPU sandboxes included, that takes
   * about two seconds and needs no network access: the platform provides
   * `ipykernel` and Deno. Python code needs Python in the image. The
   * platform's Deno needs glibc, so TypeScript and JavaScript on a musl-based
   * image (such as Alpine) need a `deno` built for it on the image's `PATH`.
   * A Python the platform's `ipykernel` does not cover installs `ipykernel`
   * from PyPI (`pypi.org`, `files.pythonhosted.org`) on its first run, which
   * a network policy must allow: any Python other than CPython 3.9 to 3.14 on
   * glibc or 3.11 to 3.13 on musl, a free-threaded build, and a Python on an
   * image with glibc older than 2.26. A macOS sandbox still
   * installs the kernel, which takes a few seconds longer: Python installs
   * `ipykernel` from PyPI unless the image's Python already has it and its
   * `venv` module, and TypeScript and JavaScript download Deno from
   * `dl.deno.land` unless `deno` is on the image's `PATH`; under a network
   * policy that blocks those hosts, allow those domains, or use an image
   * whose Python has `ipykernel` and `venv` and that has `deno` on its
   * `PATH`. When the sandbox ends the run before the code reaches a kernel
   * (most often a kernel that could not be installed or started), this throws `KernelUnavailableError` (503,
   * source `SDK`) carrying the sandbox's setup diagnostic. A run that waited
   * behind another run in an explicit context that ended meanwhile (its
   * kernel exited, or the context was deleted) throws `SessionEndedError`
   * (410, source `SDK`) carrying the sandbox's diagnostic instead. A kernel
   * that stops during the run returns the output produced so far with
   * `process.reason === 'lost'`; its state is gone. Context-free runs start
   * a new kernel on the next run; an explicit context has ended, and every
   * later run in it throws SESSION_ENDED until it is deleted and created
   * again.
   *
   * A `code` that is not a string, or an empty `language`, throws
   * `BadRequestError` before any request. Once the run has ended, a log that
   * does not end after 4,096 pages or 256 MiB of frame data throws
   * `PayloadTooLargeError` rather than return part of it; a result that
   * timed out reads at most eight log pages instead.
   */
  public async run(code: string, options: InterpreterRunOptions = {}): Promise<InterpreterResult> {
    assertKnownOptions('InterpreterRunOptions', options, RUN_OPTION_KEYS)
    interpreterCode(code)
    if (options.language !== undefined) interpreterLanguage(options.language)
    const timeoutMs = secondsToMs('timeoutSeconds', options.timeoutSeconds)
    const signal = callSignal(options.signal)
    if (options.isolated && options.context !== undefined) {
      throw badRequest('isolated runs cannot also target an explicit interpreter context')
    }
    throwIfAborted(signal, 'interpreter run')
    try {
      return await this.runChecked(code, options, timeoutMs, signal)
    } catch (error) {
      throw abortAware(error, signal, 'interpreter run')
    }
  }

  private async runChecked(code: string, options: InterpreterRunOptions, timeoutMs: number | undefined, signal: AbortSignal | undefined): Promise<InterpreterResult> {
    if (options.context !== undefined) {
      const context = this.connectContext(options.context, options.language)
      checkContextLanguage(options.language, context.language)
      if (options.env !== undefined) {
        throw badRequest('env is only supported when creating a context or running without an explicit context')
      }
      return runContext(context, code, options.cwd, timeoutMs, signal)
    }
    const language = options.language ?? 'python'
    if (options.isolated) {
      // The throwaway session's POST /sessions is part of this run and spends
      // the same caller budget as the execution itself (matches Python).
      const startedAt = Date.now()
      const sessionId = isolatedContextId(language)
      // The response is the truth: run in and clean up the id the sandbox
      // returned (its queue), even if it differs from the requested one.
      let cleanupId = sessionId
      try {
        const created = interpreterSessionFromWire(await this.transport.post<toolbox.SessionDto>('/sessions', {
          id: sessionId,
          kernel: language,
          cwd: options.cwd,
          env: options.env,
        }, withSignal(setupConfig(timeoutMs, timeoutMs), signal)), sessionId)
        cleanupId = created.id
        const remaining = remainingBudgetMs(timeoutMs, startedAt)
        if (timeoutMs !== undefined && timeoutMs > 0 && remaining !== undefined && remaining <= 0) {
          throw createDaytonaError('interpreter run timed out while creating its isolated context', 408, 'REQUEST_TIMEOUT', 'SDK')
        }
        // The context was created in `cwd`; the run takes it from there.
        return await runContext(this.bindContext(created.id, language), code, undefined, remaining, signal)
      } finally {
        await this.deleteContextBestEffort(cleanupId, this.queueFor(cleanupId))
      }
    }
    return this.queueFor(implicitContextId(language)).run(
      timeoutMs,
      async (remainingTimeout) => {
        const deadline = remainingTimeout === undefined ? undefined : Date.now() + remainingTimeout
        const handle = await startProcess(this.transport, this.sandboxId, {
          code,
          kind: 'code',
          language,
          cwd: options.cwd,
          env: options.env,
          keepLogs: 'on_exit_ttl',
        }, withSignal(setupConfig(timeoutMs, remainingTimeout), signal))
        const timeoutAfterStart = deadline === undefined ? undefined : Math.max(0, deadline - Date.now())
        return collectResult(handle, timeoutAfterStart, deadline, signal)
      },
      timedOutInterpreterResult,
      signal,
    )
  }
}
