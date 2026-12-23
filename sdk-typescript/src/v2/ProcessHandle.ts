/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { encodeQuery, HttpTransport, sseMessages, streamEventTooLarge, websocketHeadersSupported } from './http.js'
import type {
  KillOptions, LogPage, LogsOptions, ProcessHandleJSON, ProcessInfo, ProcessKind, PtyAttachOptions, StreamLogEvent, StreamLogsOptions,
  WaitProcessOptions, WaitResult,
} from './types.js'
import type * as toolbox from './gen/toolbox-types.js'
import { ConnectionError, ClientTimeoutError, DaytonaError, UnsupportedOperationError } from './errors/DaytonaError.js'
import {
  base64Encode, frameFromWire, invalidPtyVerbError, logFrameBytes, invalidStdinVerbError, processFromWire,
  processRecordReadTimeoutMs, processWaitHoldMs, remainingWaitBudgetMs, exactMs, signalWire, streamEvent, terminalDimension, waitResult,
  PROCESS_WAIT_ROUND_MS, WAIT_READ_SLACK_MS, WAIT_TRANSPORT_RETRY_LIMIT,
} from './ProcessWire.js'
import type { LogFrameWire, LogsWire } from './ProcessWire.js'
import { assertInternal } from './internal.js'
import { logPageFromWire } from './toolboxModels.js'
import type { Internal } from './internal.js'
import { assertKnownOptions, badRequest, optionKeys, waitDeadline } from './options.js'
import { deepFrozen } from './frozen.js'
import { pathSegment } from './pathSegment.js'
import { queryText } from './pageParams.js'
import { abortAware, callSignal, throwIfAborted } from './abort.js'
import { LOG_COLLECTION_MAX_BYTES, LOG_COLLECTION_MAX_PAGES, logTooLong } from './logCollection.js'
import { identityText, inspectAsString } from '../diagnostics.js'

const LOGS_OPTION_KEYS = optionKeys<LogsOptions>()({ cursor: true, limit: true, encoding: true, signal: true })
const STREAM_LOGS_OPTION_KEYS = optionKeys<StreamLogsOptions>()({ cursor: true, limit: true, encoding: true, signal: true })
// A followed log the server ends without eof, and one that cannot be read to
// its end. The second names no cursor: a stream cut before its first event has
// none but the one the caller started from.
const LOG_STREAM_ENDED = "process log stream ended before eof; resume from the last event's cursor"
const LOG_STREAM_FAILED = "process log stream failed before eof"
const WAIT_OPTION_KEYS = optionKeys<WaitProcessOptions>()({ timeoutSeconds: true, signal: true })
const KILL_OPTION_KEYS = optionKeys<KillOptions>()({ signal: true, escalateAfterSeconds: true, escalateTo: true })
const ATTACH_OPTION_KEYS = optionKeys<PtyAttachOptions>()({ cursor: true })

interface WebSocketCtor {
  new (url: string, options?: string | string[] | { readonly headers: Readonly<Record<string, string>> }): WebSocketLike
}
interface WebSocketLike {
  binaryType: string
  readyState: number
  send(data: string | ArrayBufferLike | Blob | ArrayBufferView): void
  close(code?: number, reason?: string): void
  addEventListener(type: 'open', listener: () => void): void
  addEventListener(type: 'message', listener: (event: { data: unknown }) => void): void
  addEventListener(type: 'error', listener: (event: unknown) => void): void
  addEventListener(type: 'close', listener: (event: { code?: number; reason?: string }) => void): void
}
/** A live connection to a PTY's terminal (`handle.attach()`). `close()` disconnects; it does not stop the process. */
export interface PtyDuplex {
  readonly readable: AsyncIterable<Uint8Array>
  write(data: string | Uint8Array): void
  close(): void
}

/**
 * Handle for one sandbox process. Returned by `process.start()` /
 * `process.connect()` and the PTY and session namespaces, never constructed
 * directly. `toJSON()` gives an identity `sandbox.process.connect()` accepts
 * on any worker.
 */
export class ProcessHandle {
  public readonly id: string
  public readonly sandboxId: string
  public readonly kind?: ProcessKind
  private readonly transport: HttpTransport
  // Whether a record of this process showed no execution timeout (its create
  // response, a `get()`, or a record a wait read): then a `timed_out` wait
  // round is an expired long poll, never the process's own deadline. The
  // timeout is fixed at create.
  private noExecutionTimeout = false

  /** @internal */
  constructor(token: Internal, transport: HttpTransport, sandboxId: string, processId: string, kind?: ProcessKind)
  /** Built by the SDK: get it from `sandbox.process.start()` or `connect()`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: HttpTransport, sandboxId: string, processId: string, kind?: ProcessKind) {
    assertInternal(token, 'ProcessHandle')
    this.transport = transport
    this.sandboxId = sandboxId
    this.id = processId
    if (kind !== undefined) this.kind = kind
  }

  /** @internal Records the execution timeout a record of this process reported (`undefined`: none). */
  public observeExecutionTimeout(executionTimeoutSeconds: number | undefined): void {
    this.noExecutionTimeout = !executionTimeoutSeconds
  }

  /** The handle's JSON-safe identity, for `sandbox.process.connect()`. */
  public toJSON(): ProcessHandleJSON {
    return this.kind === undefined
      ? { sandboxId: this.sandboxId, processId: this.id }
      : { sandboxId: this.sandboxId, processId: this.id, kind: this.kind }
  }

  /** The handle's identity, `ProcessHandle(sandboxId='…', id='…', kind='…')`; `util.inspect()` shows the same. */
  public toString(): string {
    return identityText('ProcessHandle', { sandboxId: this.sandboxId, id: this.id, kind: this.kind })
  }

  /** Fetch current process metadata. */
  public async get(): Promise<ProcessInfo> {
    const info = processFromWire(await this.transport.get<toolbox.ProcessDto>(`/processes/${pathSegment(this.id, 'process id')}`))
    this.observeExecutionTimeout(info.executionTimeoutSeconds)
    return info
  }

  /** Read one page of the process log, from `cursor`. */
  public async logs(options: LogsOptions = {}): Promise<LogPage> {
    assertKnownOptions('LogsOptions', options, LOGS_OPTION_KEYS)
    const signal = callSignal(options.signal)
    throwIfAborted(signal, 'process log read')
    const query = encodeQuery({ cursor: options.cursor, limit: options.limit, encoding: options.encoding })
    const data = await this.transport.get<LogsWire>(`/processes/${pathSegment(this.id, 'process id')}/logs${query}`, signal === undefined ? undefined : { signal })
      .catch((error: unknown) => { throw abortAware(error, signal, 'process log read') })
    return logPageFromWire(data)
  }

  /**
   * Follow the process log as it is written, replaying from `cursor`. Yields
   * one {@link StreamLogEvent} per server event: `log` (a frame), `state`
   * (the process became terminal), `warning` (frames before
   * `firstAvailableCursor` were evicted) and `eof`. A stream error throws the
   * typed error for its code. The server ends the stream with `eof`, so an
   * iteration that ends normally has the whole log; a stream cut short, or one
   * that ends without `eof`, throws `ConnectionError`: resume with
   * `streamLogs({ cursor })` from the last event's cursor. Aborting `signal`
   * ends the stream with the runtime's `AbortError`, as `fetch` does (unlike
   * the cancellation error of the other calls that take a signal).
   */
  public async *streamLogs(options: StreamLogsOptions = {}): AsyncIterable<StreamLogEvent> {
    assertKnownOptions('StreamLogsOptions', options, STREAM_LOGS_OPTION_KEYS)
    const signal = callSignal(options.signal)
    const query = encodeQuery({ cursor: options.cursor, limit: options.limit, encoding: options.encoding, follow: true })
    const headers: Record<string, string> = { Accept: 'text/event-stream' }
    if (options.cursor) headers['Last-Event-ID'] = options.cursor
    const response = await this.transport.fetch(`/processes/${pathSegment(this.id, 'process id')}/logs${query}`, { headers, signal })
    // Every event is bounded by the client's maxResponseBytes as its bytes
    // arrive, so no single event (a huge or never-terminated one) is unbounded.
    const limit = this.transport.maxResponseBytes
    const bound = { limit: () => (limit > 0 ? limit : undefined), tooLarge: () => streamEventTooLarge('process log stream', limit) }
    for await (const message of sseMessages(response, bound, LOG_STREAM_FAILED)) {
      const event = streamEvent(message)
      if (event === undefined) continue
      yield event
      // The log is complete: nothing after eof is read (leaving the loop
      // cancels the body).
      if (event.type === 'eof') return
    }
    // The server ends a followed log with eof (or an error event); a body that
    // ends without one was cut short, like a watch stream that ends.
    throw new ConnectionError(LOG_STREAM_ENDED)
  }

  /** Write to the stdin of an exec or pty process created with stdin='open'. */
  public async writeStdin(data: string | Uint8Array): Promise<void> {
    if (this.kind === 'code' || this.kind === 'session') throw invalidStdinVerbError('writeStdin', this.kind)
    const body: toolbox.StdinRequest = typeof data === 'string'
      ? { data }
      : { data: base64Encode(data), encoding: 'base64' }
    await this.transport.post<void>(`/processes/${pathSegment(this.id, 'process id')}/stdin`, body)
  }

  /**
   * Close the stdin of an exec process (EOF). On a code or session handle it
   * throws `UnsupportedOperationError` before any request. A pty has no
   * end-of-input signal of its own: on a pty handle the sandbox answers `BadRequestError` (400,
   * "send ^D (0x04) as data instead"). Write `'\x04'`
   * (Ctrl-D) with {@link writeStdin} instead: in the terminal's default
   * (canonical) mode, at the start of a line, the program reads it as end of
   * input; a program that puts the terminal in raw mode receives the byte as
   * data.
   */
  public async closeStdin(): Promise<void> {
    if (this.kind === 'code' || this.kind === 'session') throw invalidStdinVerbError('closeStdin', this.kind)
    await this.transport.post<void>(`/processes/${pathSegment(this.id, 'process id')}/stdin`, { data: '', eof: true })
  }

  /**
   * Wait until the process ends. `timeoutSeconds` is the caller's wait budget
   * (omitted or `0` waits until it ends); on expiry the result is
   * `{ reason: 'timed_out' }` and the process keeps running. The wait is a
   * series of requests the sandbox holds for at most 30 seconds each (each
   * read is bounded at 35 seconds), so no single request stays open for the
   * whole budget; a dropped or stalled round is retried within the budget. A
   * round that ends `timed_out` is followed by a read of the process record,
   * which tells an expired round from the process's own execution timeout,
   * unless a record already showed that the process has none and the round
   * answered a bare `timed_out` (no exit code, no signal). A timed-out wait may
   * return a few seconds past the budget: the process record is read once
   * after the last round, so a process that ended with it is reported.
   */
  public async wait(options: WaitProcessOptions = {}): Promise<WaitResult> {
    assertKnownOptions('WaitProcessOptions', options, WAIT_OPTION_KEYS)
    const deadline = waitDeadline(options.timeoutSeconds)
    const signal = callSignal(options.signal)
    let consecutiveTransportFailures = 0
    for (;;) {
      throwIfAborted(signal, 'process wait')
      const remaining = deadline === undefined ? undefined : remainingWaitBudgetMs(deadline)
      if (remaining !== undefined && remaining <= 0) return deepFrozen({ reason: 'timed_out' })
      // One bounded round: its read ends with the hold plus slack, so a
      // stalled request costs one round, never the whole wait.
      const holdMs = processWaitHoldMs(remaining)
      try {
        const data = await this.transport.get<toolbox.ExitResult>(
          `/processes/${pathSegment(this.id, 'process id')}/wait${encodeQuery({ timeoutMs: holdMs })}`,
          { timeout: holdMs + WAIT_READ_SLACK_MS, signal },
        )
        // One retried unit: the long-poll plus, on `timed_out`, the record
        // read; the failure streak resets only when both succeed.
        const result = waitResult(data)
        if (result.reason !== 'timed_out') return result
        // `timed_out` is either an expired long-poll or a command its own
        // deadline stopped, and the record says which. A process with no
        // execution timeout has no deadline of its own, so a bare `timed_out`
        // (no exit code, no signal: the expired hold's answer) needs no record.
        // The record is read after the round that spends the budget too (the
        // round whose hold is the rest of the budget, or one answered after the
        // budget ran out), so a process that ended with that round is reported,
        // not `timed_out`. The read is bounded like a round, never by the whole
        // budget.
        if (
          this.noExecutionTimeout && result.exitCode === undefined && result.signal === undefined
          && !(remaining !== undefined && remaining <= PROCESS_WAIT_ROUND_MS)
          && (deadline === undefined || remainingWaitBudgetMs(deadline) > 0)
        ) {
          consecutiveTransportFailures = 0
          continue
        }
        const record = await this.transport.get<toolbox.ProcessDto>(
          `/processes/${pathSegment(this.id, 'process id')}`,
          { timeout: processRecordReadTimeoutMs(deadline === undefined ? undefined : remainingWaitBudgetMs(deadline)), signal },
        )
        consecutiveTransportFailures = 0
        // Checked in full, as everywhere a process record is read: a record
        // without `state` is malformed, never "still running".
        const info = processFromWire(record)
        this.observeExecutionTimeout(info.executionTimeoutSeconds)
        if (info.state === 'terminal') return waitResult(record)
        if (deadline !== undefined && remainingWaitBudgetMs(deadline) <= 0) return deepFrozen({ reason: 'timed_out' })
      } catch (error) {
        throwIfAborted(signal, 'process wait')
        if (!(error instanceof ConnectionError || error instanceof ClientTimeoutError)) throw error
        consecutiveTransportFailures += 1
        if (deadline !== undefined && remainingWaitBudgetMs(deadline) <= 0) return deepFrozen({ reason: 'timed_out' })
        if (consecutiveTransportFailures > WAIT_TRANSPORT_RETRY_LIMIT) throw error
      }
    }
  }

  /**
   * Send a signal (default `TERM`), optionally escalating to `escalateTo`
   * (default `KILL`) after `escalateAfterSeconds`. Signals are bare names
   * (`TERM`, not `SIGTERM`; case-insensitive). `escalateAfterSeconds` is at
   * most 600, and `escalateTo` needs `escalateAfterSeconds`; anything else
   * throws `BadRequestError` before any request. An interactive shell (a PTY
   * started with no command) ignores `TERM`: stop one with `{ signal: 'HUP' }`
   * or `{ signal: 'KILL' }`, or pass `escalateAfterSeconds` to follow `TERM`
   * with `KILL`.
   */
  public async kill(options: KillOptions = {}): Promise<void> {
    assertKnownOptions('KillOptions', options, KILL_OPTION_KEYS)
    await this.transport.post<void>(`/processes/${pathSegment(this.id, 'process id')}/signals`, signalRequest(options))
  }

  /**
   * Resize a PTY. `cols` and `rows` are each an integer from 1 to 65535; a
   * Windows sandbox takes at most 32767 and refuses a larger value with
   * `BadRequestError`.
   */
  public async resize(cols: number, rows: number): Promise<void> {
    if (this.kind !== undefined && this.kind !== 'pty') throw invalidPtyVerbError('resize', this.kind)
    const body = { cols: terminalDimension(cols, 'cols'), rows: terminalDimension(rows, 'rows') }
    await this.transport.post<void>(`/processes/${pathSegment(this.id, 'process id')}/resize`, body)
  }

  /**
   * Delete the process and its logs, stopping it first if it is running.
   * Refused (`UnsupportedOperationError`) for a running code cell, and for a
   * session command that has not stopped within 5 s: delete its session.
   */
  public async delete(): Promise<void> {
    await this.transport.delete<void>(`/processes/${pathSegment(this.id, 'process id')}`)
  }

  /**
   * Connect to a PTY's terminal. Without `cursor` the connection carries live
   * output only; with one, the output written after it is replayed first.
   * The connection's `readable` ends when the terminal closes, and throws
   * `ConnectionError` when the connection is lost or the sandbox refuses
   * `cursor`. A refused connection rejects with the process's own error
   * where the sandbox reports one (`NotFoundError` for a process that does
   * not exist), else `ConnectionError`.
   */
  public async attach(options: PtyAttachOptions = {}): Promise<PtyDuplex> {
    if (this.kind !== undefined && this.kind !== 'pty') throw invalidPtyVerbError('attach', this.kind)
    assertKnownOptions('PtyAttachOptions', options, ATTACH_OPTION_KEYS)
    const { cursor } = options
    if (cursor !== undefined && (typeof cursor !== 'string' || cursor === '')) throw badRequest('cursor must be a non-empty string')
    return this.openTerminal(cursor === undefined ? undefined : queryText(cursor, 'cursor'), [])
  }

  /**
   * @internal `pty.attach()`: replays the terminal from its first output.
   * The cursor is opaque, so it comes from a first-page log read, whose
   * frames are delivered before the connection's. A log whose start the
   * sandbox no longer keeps (`keepLogs: 'none'` drops it when the process
   * ends) is replayed from its first available position, or, when there is
   * none, the connection is live only, as an attach without a cursor is.
   */
  public async attachFromStart(): Promise<PtyDuplex> {
    let page: LogPage
    try {
      page = await this.logs({ encoding: 'base64' })
    } catch (error) {
      const resume = expiredCursorResume(error)
      if (resume === null) throw error
      return this.openTerminal(resume, [])
    }
    return this.openTerminal(page.nextCursor, page.items.map((frame) => logFrameBytes(frame.data)))
  }

  private async openTerminal(cursor: string | undefined, initial: readonly Uint8Array[]): Promise<PtyDuplex> {
    const ctor = (globalThis as { WebSocket?: WebSocketCtor }).WebSocket
    if (!ctor) throw new UnsupportedOperationError('WebSocket is not available in this runtime', { statusCode: 400, code: 'UNSUPPORTED_OPERATION', source: 'SDK' })
    const url = new URL(`${this.transport.baseUrl}/processes/${pathSegment(this.id, 'process id')}/attach`)
    let socket: WebSocketLike
    if (websocketHeadersSupported()) {
      // The credential rides the upgrade's Authorization header; the URL never carries it.
      if (cursor !== undefined) url.searchParams.set('cursor', cursor)
      const token = await this.transport.resolveToken()
      socket = new ctor(webSocketUrl(url), token ? { headers: { Authorization: `Bearer ${token}` } } : undefined)
    } else {
      // A browser WebSocket cannot send headers: the URL carries only a
      // short-lived sandbox token, never an API credential.
      url.searchParams.set('daytona_token', await this.transport.resolveUrlToken())
      if (cursor !== undefined) url.searchParams.set('cursor', cursor)
      socket = new ctor(webSocketUrl(url))
    }
    socket.binaryType = 'arraybuffer'
    await new Promise<void>((resolve, reject) => {
      let settled = false
      const refuse = (failure: ConnectionError): void => {
        if (settled) return
        settled = true
        socket.close()
        void this.attachFailure(failure).then(reject)
      }
      socket.addEventListener('open', () => {
        if (settled) return
        settled = true
        resolve()
      })
      socket.addEventListener('error', () => refuse(new ConnectionError('WebSocket attach failed')))
      // A socket that closes before it opens must not leave attach() pending.
      socket.addEventListener('close', () => refuse(new ConnectionError('WebSocket closed before the attach completed')))
    })
    return terminalConnection(socket, initial, cursor, (from) => this.logTailPage(from), this.id)
  }

  /**
   * Why an attach was refused. A WebSocket hides the handshake's status (a
   * browser reports none), so the process is read once, on this failure path
   * only: its own error (404 `PROCESS_NOT_FOUND`, 401, 403) or a kind that
   * cannot attach explains it; otherwise the connection error stands.
   */
  private async attachFailure(failure: ConnectionError): Promise<Error> {
    let info: ProcessInfo
    try {
      info = await this.get()
    } catch (error) {
      if (!(error instanceof DaytonaError) || error.source === 'SDK' || error.statusCode === undefined
        || error.statusCode < 400 || error.statusCode >= 500) return failure
      // A fresh error of this read: the refused connection is its cause, unless it has one.
      if (error.cause === undefined) Object.defineProperty(error, 'cause', { value: failure, writable: true, enumerable: true, configurable: true })
      return error
    }
    return info.kind !== 'pty' && info.kind !== 'unknown' ? invalidPtyVerbError('attach', info.kind) : failure
  }

  /**
   * One page of the log after `cursor`, for a replaying connection the
   * sandbox closed before sending anything: a process that ended before the
   * connection opened gets no replay over it, so its last output is read
   * from the log, a page at a time as the caller reads. `next` is absent at
   * the end of the log. A position the sandbox no longer keeps moves on to
   * its first available one, or ends the log when there is none.
   */
  private async logTailPage(cursor: string): Promise<TailPage> {
    let page: LogPage
    try {
      page = await this.logs({ cursor, encoding: 'base64' })
    } catch (error) {
      const resume = expiredCursorResume(error)
      if (resume === null) throw error
      return resume === undefined ? { chunks: [] } : { chunks: [], next: resume }
    }
    const chunks = page.items.map((frame) => logFrameBytes(frame.data))
    const done = page.eof || page.nextCursor === '' || page.nextCursor === cursor
    return done ? { chunks } : { chunks, next: page.nextCursor }
  }
}
inspectAsString(ProcessHandle.prototype)

function webSocketUrl(url: URL): string {
  return url.toString().replace(/^http:/, 'ws:').replace(/^https:/, 'wss:')
}

/**
 * For a `CURSOR_EXPIRED` refusal, the first position the log still has
 * (`undefined` when it names none); `null` for any other error.
 */
function expiredCursorResume(error: unknown): string | undefined | null {
  if (!(error instanceof DaytonaError) || error.code !== 'CURSOR_EXPIRED') return null
  return error.firstAvailableCursor === undefined || error.firstAvailableCursor === '' ? undefined : error.firstAvailableCursor
}

interface TailPage {
  readonly chunks: readonly Uint8Array[]
  readonly next?: string
}

/** Close codes that end a terminal connection normally: a normal close, going away, and a close frame with no status. */
const NORMAL_CLOSE_CODES: ReadonlySet<number> = new Set([1000, 1001, 1005])

function closeError(code: number | undefined, reason: string | undefined): ConnectionError {
  const status = code === undefined ? 'WebSocket closed' : `WebSocket close ${code}`
  return new ConnectionError(reason ? `the terminal connection closed: ${reason} (${status})` : `the terminal connection closed (${status})`)
}

function terminalConnection(
  socket: WebSocketLike, initial: readonly Uint8Array[], cursor: string | undefined,
  readTailPage: (cursor: string) => Promise<TailPage>,
  processId: string,
): PtyDuplex {
  const queue: Uint8Array[] = initial.filter((chunk) => chunk.byteLength > 0)
  const waiters: Array<{ resolve: (value: IteratorResult<Uint8Array>) => void; reject: (error: unknown) => void }> = []
  let received = false
  let closedLocally = false
  let ended = false
  let failure: Error | undefined
  // The log position still to read once the socket closed, and whether a page read is in flight.
  let tail: string | undefined
  let reading = false
  // Cursors the tail has read from: a repeated one ends it, as in every cursor walk; it stops at the
  // log collection ceiling of pages and decoded bytes.
  const seen = new Set<string>()
  let tailPages = 0
  let tailBytes = 0
  const deliver = (bytes: Uint8Array): void => {
    const waiter = waiters.shift()
    if (waiter) waiter.resolve({ value: bytes, done: false })
    else queue.push(bytes)
  }
  const end = (error?: Error): void => {
    ended = true
    tail = undefined
    const pending = waiters.splice(0)
    // The error is thrown once: to the reads waiting now, else to the next one.
    failure = pending.length === 0 ? error : undefined
    for (const waiter of pending) {
      if (error === undefined) waiter.resolve({ value: new Uint8Array(), done: true })
      else waiter.reject(error)
    }
  }
  const readTail = (): void => {
    if (reading || tail === undefined || waiters.length === 0) return
    if (tailPages >= LOG_COLLECTION_MAX_PAGES) return end(logTooLong(processId))
    reading = true
    tailPages++
    seen.add(tail)
    readTailPage(tail).then((page) => {
      reading = false
      if (tail === undefined) return
      for (const chunk of page.chunks) tailBytes += chunk.byteLength
      if (tailBytes > LOG_COLLECTION_MAX_BYTES) return end(logTooLong(processId))
      for (const chunk of page.chunks) if (chunk.byteLength > 0) deliver(chunk)
      if (page.next === undefined || seen.has(page.next)) end()
      else {
        tail = page.next
        readTail()
      }
    }, (error: unknown) => {
      reading = false
      if (tail === undefined) return
      end(error instanceof Error ? error : new ConnectionError('the terminal log could not be read'))
    })
  }
  socket.addEventListener('message', (event) => {
    received = true
    deliver(bytesFromMessage(event.data))
  })
  socket.addEventListener('close', (event) => {
    if (closedLocally) return end()
    if (event.code !== undefined && !NORMAL_CLOSE_CODES.has(event.code)) return end(closeError(event.code, event.reason))
    if (cursor === undefined || received) return end()
    tail = cursor
    readTail()
  })
  return {
    readable: {
      [Symbol.asyncIterator](): AsyncIterator<Uint8Array> {
        return {
          next: () => {
            const value = queue.shift()
            if (value) return Promise.resolve({ value, done: false })
            if (ended) {
              const error = failure
              failure = undefined
              return error === undefined ? Promise.resolve({ value: new Uint8Array(), done: true }) : Promise.reject(error)
            }
            return new Promise((resolve, reject) => {
              waiters.push({ resolve, reject })
              readTail()
            })
          },
        }
      },
    },
    write: (data) => socket.send(typeof data === 'string' ? data : data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength)),
    close: () => {
      closedLocally = true
      if (tail !== undefined) end()
      socket.close()
    },
  }
}

/** The longest escalation delay the toolbox takes (`escalateAfterMs`). */
const ESCALATE_AFTER_MAX_MS = 600_000

/** `kill()`'s request body; an `escalateTo` without `escalateAfterSeconds` would never be sent, so it is refused. */
function signalRequest(options: KillOptions): toolbox.SignalRequest {
  const signal = signalWire(options.signal === undefined ? 'TERM' : options.signal, 'signal')
  const seconds = options.escalateAfterSeconds
  if (seconds === undefined) {
    if (options.escalateTo !== undefined) throw badRequest('escalateTo needs escalateAfterSeconds')
    return { signal }
  }
  // Rounded up to whole milliseconds, as sent, before the cap applies.
  const escalateAfterMs = typeof seconds === 'number' && Number.isFinite(seconds) && seconds > ESCALATE_AFTER_MAX_MS
    ? ESCALATE_AFTER_MAX_MS + 1
    : exactMs('escalateAfterSeconds', seconds)
  if (escalateAfterMs === undefined || escalateAfterMs > ESCALATE_AFTER_MAX_MS) {
    throw badRequest(`escalateAfterSeconds must be at most ${ESCALATE_AFTER_MAX_MS / 1000} seconds`)
  }
  const escalateTo = signalWire(options.escalateTo === undefined ? 'KILL' : options.escalateTo, 'escalateTo')
  return { signal, escalateAfterMs, escalateTo }
}

function bytesFromMessage(data: unknown): Uint8Array {
  if (typeof data === 'string') return new TextEncoder().encode(data)
  if (data instanceof ArrayBuffer) return new Uint8Array(data)
  if (ArrayBuffer.isView(data)) return new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
  return new Uint8Array()
}
