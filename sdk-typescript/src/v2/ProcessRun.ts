/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { HttpTransport } from './http.js'
import { encodeQuery } from './http.js'
import type * as toolbox from './gen/toolbox-types.js'
import type { LogFrame, LogPage, ProcessResult, RunKeepLogs, WaitResult } from './types.js'
import { ProcessHandle } from './ProcessHandle.js'
import {
  bodyFor, frameFromWire, processFromWire, processWaitHoldMs, runKeepLogs, runStdin, secondsToMs, startedProcessKind, waitResult,
  WAIT_READ_SLACK_MS,
} from './ProcessWire.js'
import type { ProcessSpec } from './ProcessWire.js'
import { INTERNAL } from './internal.js'
import { logPageFromWire } from './toolboxModels.js'
import { deepFrozen } from './frozen.js'
import { abortAware, callSignal, throwIfAborted } from './abort.js'
import { LOG_COLLECTION_MAX_BYTES, LOG_COLLECTION_MAX_PAGES, logTooLong, utf8Length } from './logCollection.js'

/** Bound toolbox identity shared by ordinary commands and shell-session commands. */
export interface ProcessBinding {
  readonly transport: HttpTransport
  readonly sandboxId: string
}

/** Bound snapshots prevent a live process from out-writing the log paginator. */
export const TIMED_OUT_LOG_PAGE_LIMIT = 8

export { LOG_COLLECTION_MAX_BYTES, LOG_COLLECTION_MAX_PAGES, utf8Length } from './logCollection.js'

export async function collectAllLogs(handle: ProcessHandle, options: { maxPages?: number; signal?: AbortSignal; maxBytes?: number } = {}): Promise<LogFrame[]> {
  return (await collectLogPages(handle, options)).flatMap((page) => page.items)
}

/**
 * The log's pages from its retained head (a page's `truncatedHead` marks frames removed before it).
 *
 * Ends at the log's end, an empty page, or a next cursor this walk already read
 * from. Past `LOG_COLLECTION_MAX_PAGES` pages or `LOG_COLLECTION_MAX_BYTES` bytes
 * of frame data it throws `PayloadTooLargeError` (413, `PAYLOAD_TOO_LARGE`, source `SDK`).
 */
export async function collectLogPages(
  handle: ProcessHandle,
  options: { maxPages?: number; signal?: AbortSignal; maxBytes?: number } = {},
): Promise<LogPage[]> {
  const maxBytes = Math.min(options.maxBytes ?? LOG_COLLECTION_MAX_BYTES, LOG_COLLECTION_MAX_BYTES)
  const pages: LogPage[] = []
  const seen = new Set<string>()
  let cursor: string | undefined
  let dataBytes = 0
  for (;;) {
    if (options.maxPages !== undefined && pages.length >= options.maxPages) return pages
    if (pages.length >= LOG_COLLECTION_MAX_PAGES) throw logTooLong(handle.id)
    const page = await handle.logs({ cursor, signal: options.signal })
    pages.push(page)
    for (const frame of page.items) dataBytes += utf8Length(frame.data)
    if (dataBytes > maxBytes) throw logTooLong(handle.id)
    if (cursor !== undefined) seen.add(cursor)
    if (page.eof || !page.nextCursor || seen.has(page.nextCursor) || page.items.length === 0) return pages
    cursor = page.nextCursor
  }
}

/** Create a process; `config.timeout` (ms, `0` = unbounded) bounds the create request itself. */
export async function startProcess(
  transport: HttpTransport,
  sandboxId: string,
  spec: ProcessSpec,
  config?: { readonly timeout?: number; readonly signal?: AbortSignal },
): Promise<ProcessHandle> {
  const body = bodyFor(spec)
  const data = await transport.post<toolbox.ProcessDto>('/processes', body, config)
  const info = processFromWire(data)
  const handle = new ProcessHandle(INTERNAL, transport, sandboxId, info.id, startedProcessKind(data, body))
  handle.observeExecutionTimeout(info.executionTimeoutSeconds)
  return handle
}

/** `process.run()` / `session.run()`: start, wait within `timeoutSeconds`, collect the output. */
export async function runProcess(
  binding: ProcessBinding,
  spec: ProcessSpec,
  options: { readonly timeoutSeconds?: number; readonly keepLogs?: RunKeepLogs; readonly signal?: unknown; readonly what: string },
): Promise<ProcessResult> {
  const body = bodyFor({ ...spec, stdin: runStdin(spec.stdin), keepLogs: runKeepLogs(options.keepLogs) })
  // Reject invalid caller budgets locally before issuing any request.
  const requestedTimeout = secondsToMs('timeoutSeconds', options.timeoutSeconds)
  const signal = callSignal(options.signal)
  throwIfAborted(signal, options.what)
  try {
    return await runStarted(binding, body, requestedTimeout, signal)
  } catch (error) {
    throw abortAware(error, signal, options.what)
  }
}

async function runStarted(
  binding: ProcessBinding,
  body: toolbox.CreateProcessRequest,
  requestedTimeout: number | undefined,
  signal: AbortSignal | undefined,
): Promise<ProcessResult> {
  // The first request holds for one wait round at most (the budget when it
  // is shorter), so a short command is one round trip; the rest of the wait
  // continues with wait(), in rounds, until the caller's deadline. The start
  // request is never retried: a failed one may still have started the process.
  const holdMs = processWaitHoldMs(requestedTimeout === undefined || requestedTimeout === 0 ? undefined : requestedTimeout)
  const query = encodeQuery({ waitMs: holdMs, logs: 'text' })
  const startedAt = Date.now()
  // The HTTP timeout must exceed the requested wait to allow its response.
  const started = await binding.transport.post<toolbox.ProcessDto>(`/processes${query}`, body, {
    timeout: holdMs + WAIT_READ_SLACK_MS,
    signal,
  })
  // The whole record is checked, as the Python SDK does: a missing `state` is malformed, never "running".
  const startedInfo = processFromWire(started)
  const handle = new ProcessHandle(
    INTERNAL, binding.transport, binding.sandboxId, startedInfo.id, startedProcessKind(started, body),
  )
  handle.observeExecutionTimeout(startedInfo.executionTimeoutSeconds)
  const settled = startedInfo.state === 'terminal'
  const remainingTimeout = requestedTimeout === undefined || requestedTimeout === 0
    ? undefined
    : Math.max(0, requestedTimeout - (Date.now() - startedAt))
  const result: WaitResult = settled
    ? waitResult(started)
    : remainingTimeout !== undefined && remainingTimeout <= 0
    ? { reason: 'timed_out' }
    : await handle.wait(remainingTimeout === undefined ? { signal } : { timeoutSeconds: remainingTimeout / 1000, signal })
  const inline = started.logs === undefined || started.logs === null ? undefined : logPageFromWire(started.logs)
  const logs = settled && inline?.eof
    ? inline.items
    : await collectAllLogs(handle, result.reason === 'timed_out' ? { maxPages: TIMED_OUT_LOG_PAGE_LIMIT, signal } : { signal })
  const stdout = logs.filter((frame) => frame.channel === 'stdout' || frame.channel === 'pty').map((frame) => frame.data).join('')
  const stderr = logs.filter((frame) => frame.channel === 'stderr').map((frame) => frame.data).join('')
  const output = logs
    .filter((frame) => frame.channel === 'stdout' || frame.channel === 'stderr' || frame.channel === 'pty')
    .map((frame) => frame.data).join('')
  return deepFrozen({ ...result, processId: handle.id, logs, stdout, stderr, output })
}
