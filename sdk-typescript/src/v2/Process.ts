/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { encodeQuery, HttpTransport } from './http.js'
import type {
  KillAllOptions, ListResult, ProcessCommand, ProcessHandleJSON, ProcessInfo, ProcessListOptions, ProcessResult,
  ProcessStartOptions, PtyStartOptions, RunOptions,
} from './types.js'
import type * as toolbox from './gen/toolbox-types.js'
import { BadRequestError, DaytonaError, createDaytonaError } from './errors/DaytonaError.js'
import { ProcessHandle } from './ProcessHandle.js'
import type { PtyDuplex } from './ProcessHandle.js'
import {
  bodyFor, commandSpec, invalidPtyVerbError, KILL_ALL_DEFAULT_TIMEOUT_SECONDS, KILL_ALL_MAX_TIMEOUT_SECONDS, knownProcessKind,
  processFromWire, processTag, terminalSpec, WAIT_READ_SLACK_MS,
} from './ProcessWire.js'
import { envelopeList, record, strList } from './toolboxModels.js'
import { runProcess, startProcess } from './ProcessRun.js'
import type { ProcessBinding } from './ProcessRun.js'
import { requireSessionId, Session } from './Session.js'
import type { CreateSessionOptions, SessionJSON } from './Session.js'
import { assertInternal, INTERNAL } from './internal.js'
import type { Internal } from './internal.js'
import { assertKnownOptions, badRequest, isPlainStringRecord, optionKeys, snapshotOptions } from './options.js'
import { deepFrozen } from './frozen.js'
import { pathSegment, refuseDotSegment } from './pathSegment.js'

// Preserve internal import paths used by the interpreter and other namespaces.
export { ProcessHandle } from './ProcessHandle.js'
export type { PtyDuplex } from './ProcessHandle.js'
export { WAIT_READ_SLACK_MS, base64Encode } from './ProcessWire.js'
export { TIMED_OUT_LOG_PAGE_LIMIT, collectAllLogs, collectLogPages, startProcess } from './ProcessRun.js'

const START_OPTION_KEYS = optionKeys<ProcessStartOptions>()({
  name: true, tag: true, cwd: true, env: true, user: true, shell: true, login: true, stdin: true,
  executionTimeoutSeconds: true, keepLogs: true,
})
const RUN_OPTION_KEYS = optionKeys<RunOptions>()({
  name: true, tag: true, cwd: true, env: true, user: true, shell: true, login: true, stdin: true,
  executionTimeoutSeconds: true, keepLogs: true, timeoutSeconds: true, signal: true,
})
const CREATE_SESSION_OPTION_KEYS = optionKeys<CreateSessionOptions>()({ tag: true, cwd: true, env: true, shell: true, login: true, name: true })
const LIST_OPTION_KEYS = optionKeys<ProcessListOptions>()({ state: true, kind: true, sessionId: true, name: true, pid: true, tag: true })
const KILL_ALL_OPTION_KEYS = optionKeys<KillAllOptions>()({ tag: true, timeoutSeconds: true })
const PTY_START_OPTION_KEYS = optionKeys<PtyStartOptions>()({
  terminal: true, cwd: true, env: true, name: true, user: true, shell: true, login: true, stdin: true,
  executionTimeoutSeconds: true, keepLogs: true, tag: true,
})

const KILL_PROCESSES = 'kill processes response'

/**
 * `killAll()`'s `timeoutSeconds` as wire milliseconds: more than 0 and at
 * most 60 seconds (the toolbox takes 1-60000 ms), rounded up to whole
 * milliseconds; omitted keeps the toolbox default of 10 seconds. The toolbox
 * has no unbounded wait, so nothing above 60 seconds means "no limit".
 */
function killAllTimeoutMs(timeoutSeconds: number | undefined): number | undefined {
  if (timeoutSeconds === undefined) return undefined
  if (typeof timeoutSeconds !== 'number' || !Number.isFinite(timeoutSeconds) || timeoutSeconds <= 0 || timeoutSeconds > KILL_ALL_MAX_TIMEOUT_SECONDS) {
    throw badRequest(`timeoutSeconds must be greater than 0 and at most ${KILL_ALL_MAX_TIMEOUT_SECONDS} seconds`)
  }
  return Math.max(1, Math.ceil(Math.round(timeoutSeconds * 1000 * 1e6) / 1e6))
}
const DEFAULT_TERMINAL_SIZE = { cols: 80, rows: 24 } as const
/** The `TERM` a PTY gets unless the caller's `env` sets one. */
const DEFAULT_PTY_TERM = 'xterm-256color'

/** A serialized handle's optional `kind`: anything present but a string is refused. */
function requireOptionalKind(value: unknown): unknown {
  if (value !== undefined && value !== null && typeof value !== 'string') {
    throw new BadRequestError('process handle identity kind must be a string', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  return value
}

function requireProcessId(value: unknown, field: 'sandboxId' | 'processId'): string {
  if (typeof value !== 'string' || value === '') {
    throw new BadRequestError(`process handle identity needs a non-empty string ${field}`, { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
  }
  if (field === 'processId') refuseDotSegment(value, 'process id')
  return value
}

/** Sandbox process namespace (`sandbox.process`). */
export class ProcessService {
  public readonly sandboxId: string
  private readonly transport: HttpTransport

  /** @internal */
  constructor(token: Internal, transport: HttpTransport, sandboxId: string)
  /** Built by the SDK: get it from `sandbox.process`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, transport: HttpTransport, sandboxId: string) {
    assertInternal(token, 'ProcessService')
    this.transport = transport
    this.sandboxId = sandboxId
  }

  /**
   * Start a detached process and return a handle immediately.
   *
   * Use {@link ProcessHandle.streamLogs}, {@link ProcessHandle.wait}, or
   * {@link ProcessHandle.kill} to control it. Prefer this for long-running
   * servers: start once, then poll the port or stream logs for readiness.
   *
   * String commands (or `{ cmd }`) run through the sandbox shell (`bash`,
   * else `sh`; pin another with `shell`). Quote globs and brackets, such as
   * `pip install -e '.[test]'`. Pass `{ argv: [...] }` to bypass the shell
   * for untrusted arguments. Plain commands do not share shell state; use
   * {@link createSession} for a persistent shell.
   *
   * @param command Shell command string, `{ cmd }`, or shell-free `{ argv }`.
   * @param options.executionTimeoutSeconds Server-side deadline in seconds;
   *   kills the process tree on expiry. Omitted or `0` means no deadline.
   * @param options.keepLogs How long the sandbox keeps the process record and
   *   log: `'on_exit_ttl'` (default, a while after the process exits),
   *   `'until_cleanup'` (until it is deleted) or `'none'` (no log).
   */
  public async start(command: ProcessCommand, options: ProcessStartOptions = {}): Promise<ProcessHandle> {
    options = snapshotOptions('ProcessStartOptions', options, START_OPTION_KEYS) ?? {}
    return startProcess(this.transport, this.sandboxId, { ...options, ...commandSpec(command), stdin: options.stdin ?? 'closed', keepLogs: options.keepLogs ?? 'on_exit_ttl' })
  }

  /**
   * Run a command, wait for its shell to exit, and collect its output.
   *
   * Normally one round trip: starts, waits (at most 30 seconds, or
   * `timeoutSeconds` if shorter), and returns inline logs. A process that
   * outlives that window is waited for in further rounds of at most 30
   * seconds each until `timeoutSeconds`, and larger output is read in further
   * calls. The start request itself is never retried: a failed start may
   * still have started the process.
   * Output is bounded by per-process retention; a timed-out result collects
   * only the first few log pages rather than chasing a live writer. Once the
   * process has ended, a log that does not end after 4,096 pages or 256 MiB
   * of frame data throws `PayloadTooLargeError` rather than return part of it.
   *
   * Strings (or `{ cmd }`) use the sandbox shell (`bash`, else `sh`; override
   * with `shell`). Quote globs and brackets (`pip install -e '.[test]'`).
   * `{ argv: [...] }` bypasses the shell for untrusted arguments. For shared
   * shell state, use {@link createSession} instead.
   *
   * Background children holding output descriptors open drain for at most
   * about two seconds after the shell exits; later output is not included.
   * Prefer {@link start} for long-running servers, or redirect their output
   * (`nohup cmd > server.log 2>&1 &`).
   *
   * @param command Shell command string, `{ cmd }`, or shell-free `{ argv }`.
   * @param options.timeoutSeconds Caller wait budget in seconds; omitted or 0
   *   waits unbounded. Expiry does not kill the process.
   * @param options.executionTimeoutSeconds Server-side deadline in seconds;
   *   kills the process tree on expiry. Omitted or `0` means no deadline.
   * @param options.stdin Only `'closed'` (default): `run()` returns no handle
   *   to write to, so `'open'` is refused; use {@link start} for that.
   * @param options.keepLogs `'on_exit_ttl'` (default) or `'until_cleanup'`;
   *   the output is read back from the log, so `'none'` is refused.
   * @param options.signal Aborting it cancels the request in flight and
   *   rejects with the cancellation error (`REQUEST_CANCELLED`, 499); the
   *   process keeps running.
   * @returns Output, stdout, stderr, logs and the exit result.
   */
  public async run(command: ProcessCommand, options: RunOptions = {}): Promise<ProcessResult> {
    options = snapshotOptions('RunOptions', options, RUN_OPTION_KEYS) ?? {}
    const { timeoutSeconds, keepLogs, signal, ...start } = options
    return runProcess(this.binding(), { ...start, ...commandSpec(command), kind: 'exec' }, { timeoutSeconds, keepLogs, signal, what: 'process run' })
  }

  /**
   * Create one persistent shell; cwd and env apply to all its commands.
   * `shell` must be a POSIX shell (bash, sh, dash, zsh, ksh) on Linux and
   * macOS; another shell is refused when the session is created.
   */
  public async createSession(options: CreateSessionOptions = {}): Promise<Session> {
    options = snapshotOptions('CreateSessionOptions', options, CREATE_SESSION_OPTION_KEYS) ?? {}
    const data = await this.transport.post<toolbox.ProcessDto>('/processes', bodyFor({ ...options, kind: 'session' }))
    return this.connectSession(processFromWire(data).id)
  }

  /** Reconnect a shell session by id or by `session.toJSON()`, without a request. */
  public connectSession(session: string | SessionJSON): Session {
    // Anything but an identity object is read as an id, so `null` names sessionId.
    if (typeof session !== 'object' || session === null) return new Session(INTERNAL, this.binding(), requireSessionId(session, 'sessionId'))
    const sandboxId = requireSessionId(session.sandboxId, 'sandboxId')
    const sessionId = requireSessionId(session?.sessionId, 'sessionId')
    if (sandboxId !== this.sandboxId) {
      throw new BadRequestError('session belongs to a different sandbox', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    }
    return new Session(INTERNAL, this.binding(), sessionId)
  }

  /** Reconnect a process by id or by `handle.toJSON()`, without a request. */
  public connect(process: string | ProcessHandleJSON): ProcessHandle {
    // Anything but an identity object is read as an id, so `null` names processId.
    if (typeof process !== 'object' || process === null) {
      return new ProcessHandle(INTERNAL, this.transport, this.sandboxId, requireProcessId(process, 'processId'))
    }
    if (requireProcessId(process.sandboxId, 'sandboxId') !== this.sandboxId) {
      throw new BadRequestError('process handle belongs to a different sandbox', { statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    }
    return new ProcessHandle(
      INTERNAL,
      this.transport,
      this.sandboxId,
      requireProcessId(process.processId, 'processId'),
      // Unknown serialized kinds read as absent; the API validates operations.
      knownProcessKind(requireOptionalKind(process.kind)),
    )
  }

  private binding(): ProcessBinding {
    return { transport: this.transport, sandboxId: this.sandboxId }
  }

  /** Fetch current process metadata by id or live name alias. */
  public async get(id: string): Promise<ProcessInfo> {
    return processFromWire(await this.transport.get<toolbox.ProcessDto>(`/processes/${pathSegment(id, 'process id')}`))
  }

  /** List processes; `tag` keeps only the processes created with that tag. */
  public async list(options: ProcessListOptions = {}): Promise<ListResult<ProcessInfo>> {
    assertKnownOptions('ProcessListOptions', options, LIST_OPTION_KEYS)
    const tag = options.tag === undefined ? undefined : processTag(options.tag)
    const query = encodeQuery({ state: options.state, kind: options.kind, sessionId: options.sessionId, name: options.name, pid: options.pid, tag })
    const data = await this.transport.get<toolbox.ProcessListResponse>(`/processes${query}`)
    const items = envelopeList(data, 'items', 'process list response', processFromWire)
    // A sandbox whose daemon predates tags ignores the filter and returns
    // every process: keep only the tagged ones.
    return deepFrozen({ items: tag === undefined ? items : items.filter((item) => item.tag === tag) })
  }

  /**
   * Kill every process created with `tag` and everything those processes
   * started, including detached descendants and the survivors of tagged
   * processes that already exited, keeping their records and logs. Returns
   * the ids of the tagged processes it stopped once none of them is running;
   * the tag can be used again right away. Processes whose records were
   * deleted or expired are stopped too but not listed. A session created with
   * the tag is itself a tagged process: this ends its shell along with its
   * commands, and the session cannot run more commands.
   *
   * @param options.tag A safe identifier (`[A-Za-z0-9._-]`, 1-128
   *   characters, not `.` or `..`).
   * @param options.timeoutSeconds How long to wait for them to exit, in
   *   seconds: more than 0 and at most 60 (default 10).
   * @throws ProcessKillIncompleteError when some were still running at the
   *   timeout, or another start or kill under the tag was in progress; calling
   *   again is safe.
   * @throws UnsupportedOperationError on macOS and on sandboxes without
   *   process containment.
   */
  public async killAll(options: KillAllOptions): Promise<readonly string[]> {
    assertKnownOptions('KillAllOptions', options, KILL_ALL_OPTION_KEYS)
    const tag = processTag(options.tag)
    const timeoutMs = killAllTimeoutMs(options.timeoutSeconds)
    const body: toolbox.KillProcessesRequest = timeoutMs === undefined ? { tag } : { tag, timeoutMs }
    const data = await this.transport.post<toolbox.KillProcessesResponse>('/processes:kill', body, {
      timeout: (timeoutMs ?? KILL_ALL_DEFAULT_TIMEOUT_SECONDS * 1000) + WAIT_READ_SLACK_MS,
    })
    return deepFrozen(strList(record(data, KILL_PROCESSES), 'processIds', KILL_PROCESSES))
  }
}

/** PTY namespace (`sandbox.pty`): interactive terminals. */
export class PtyService {
  private readonly process: ProcessService
  private readonly transport: HttpTransport

  /** @internal */
  constructor(token: Internal, process: ProcessService, transport: HttpTransport)
  /** Built by the SDK: get it from `sandbox.pty`. */
  constructor(token: Internal, ...init: never[])
  constructor(token: Internal, process: ProcessService, transport: HttpTransport) {
    assertInternal(token, 'PtyService')
    this.process = process
    this.transport = transport
  }

  /**
   * Start a detached PTY process; without `command` it runs the sandbox shell.
   * The terminal defaults to 80×24, and `TERM` is `xterm-256color` unless
   * `env` sets it.
   */
  public async start(command?: string, options: PtyStartOptions = {}): Promise<ProcessHandle> {
    options = snapshotOptions('PtyStartOptions', options, PTY_START_OPTION_KEYS) ?? {}
    // Omitted starts the default shell; anything but a string is refused.
    if (command !== undefined && typeof command !== 'string') throw badRequest('command must be a string')
    const { terminal, stdin, keepLogs, env, ...rest } = options
    if (env !== undefined && !isPlainStringRecord(env)) throw badRequest('env must be a plain object of string to string')
    return startProcess(this.transport, this.process.sandboxId, {
      ...rest,
      env: { TERM: DEFAULT_PTY_TERM, ...env },
      ...(command === undefined ? {} : { cmd: command }),
      kind: 'pty',
      terminal: terminalSpec(terminal ?? DEFAULT_TERMINAL_SIZE),
      stdin: stdin ?? 'open',
      keepLogs: keepLogs ?? 'until_cleanup',
    })
  }

  /**
   * Start a PTY and connect to its terminal. The connection delivers the
   * terminal's output from its start, including what it wrote before the
   * connection opened. With `keepLogs: 'none'` the sandbox drops the log when
   * the process ends, so the output of one that ends before the connection
   * opens is not delivered. If the connection fails, the SDK attempts to
   * delete the PTY (best effort).
   */
  public async attach(command?: string, options: PtyStartOptions = {}): Promise<Readonly<{ handle: ProcessHandle; connection: PtyDuplex }>> {
    const handle = await this.start(command, options)
    try {
      return Object.freeze({ handle, connection: await handle.attachFromStart() })
    } catch (error) {
      await handle.delete().catch(() => undefined)
      throw error
    }
  }

  /** Reconnect a PTY by id or by `handle.toJSON()`, without a request. */
  public connect(process: string | ProcessHandleJSON): ProcessHandle {
    return this.process.connect(process)
  }

  public async list(): Promise<ListResult<ProcessInfo>> {
    return this.process.list({ kind: 'pty' })
  }

  /** Stop a PTY and delete it and its log. */
  public async delete(process: string | ProcessHandleJSON): Promise<void> {
    const handle = this.connect(process)
    // Check kind before the destructive action: this namespace only owns PTYs.
    const info = await handle.get()
    if (info.kind !== 'pty') throw invalidPtyVerbError('delete', info.kind, 'pty')
    try {
      await handle.kill()
    } catch (error) {
      if (!(error instanceof DaytonaError) || error.code !== 'PROCESS_TERMINAL') throw error
    }
    await handle.delete()
  }
}
