/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createDaytonaError } from './errors/DaytonaError.js'

/**
 * The most of a log the SDK reads after its process ended: pages, and bytes of
 * frame data (UTF-8 for text, decoded for a PTY's base64). Both sit far above what a sandbox keeps of
 * one process's log, so only a log that never ends reaches them; the read then
 * throws `PayloadTooLargeError` instead of returning part of the output.
 * Same values as the Python SDK's, the Go SDK's and the CLI's.
 */
export const LOG_COLLECTION_MAX_PAGES = 4096
export const LOG_COLLECTION_MAX_BYTES = 256 * 1024 * 1024

/**
 * The ceiling the walks apply: the constants above. Tests lower it to reach
 * the byte ceiling with small pages; nothing in the SDK raises it.
 */
export const logCollectionLimits: { maxBytes: number } = { maxBytes: LOG_COLLECTION_MAX_BYTES }

/** The UTF-8 length of `text`; a lone surrogate counts as the 3 bytes it encodes to. */
export function utf8Length(text: string): number {
  let bytes = 0
  for (let i = 0; i < text.length; i++) {
    const unit = text.charCodeAt(i)
    if (unit < 0x80) bytes += 1
    else if (unit < 0x800) bytes += 2
    else if (unit >= 0xd800 && unit <= 0xdbff && i + 1 < text.length) {
      const next = text.charCodeAt(i + 1)
      if (next >= 0xdc00 && next <= 0xdfff) {
        bytes += 4
        i++
      } else bytes += 3
    } else bytes += 3
  }
  return bytes
}

/** `PayloadTooLargeError` (413, `PAYLOAD_TOO_LARGE`, source `SDK`) for a log past the ceiling. */
export function logTooLong(processId: string): Error {
  return createDaytonaError(
    `process ${processId} log is longer than the SDK reads after the process ends `
      + `(${LOG_COLLECTION_MAX_PAGES} pages or ${LOG_COLLECTION_MAX_BYTES / (1024 * 1024)} MiB); `
      + 'read it a page at a time with logs() or follow it with streamLogs()',
    413,
    'PAYLOAD_TOO_LARGE',
    'SDK',
  )
}
