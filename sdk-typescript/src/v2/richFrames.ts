/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * Rejoins the interpreter's rich payloads that the sandbox splits across log
 * frames (as Python's `_rich_frames.py`). The sandbox writes each `display`,
 * `execute_result` and `error` payload as one JSON object, and splits one
 * larger than a log frame into consecutive frames of the same channel; read
 * frame by frame, such a payload is never valid JSON. A payload is complete
 * once its outermost object closes (brackets inside JSON strings do not
 * count). A frame that does not start an object while nothing on its channel
 * is pending (a whole non-object value, or the tail of a payload whose head the
 * log no longer holds) passes through on its own. The consumer decodes every
 * payload; one that is not valid JSON was cut short or is unreadable.
 *
 * @internal
 */

export const RICH_CHANNELS: ReadonlySet<string> = new Set(['display', 'execute_result', 'error'])

/** One whole rich payload: its channel and its text. @internal */
export type RichPayload = readonly [channel: string, payload: string]

const QUOTE = 0x22
const BACKSLASH = 0x5c
const OPEN_BRACE = 0x7b
const CLOSE_BRACE = 0x7d
const OPEN_BRACKET = 0x5b
const CLOSE_BRACKET = 0x5d

class Pending {
  readonly parts: string[] = []
  private depth = 0
  private inString = false
  private escape = false

  /** Scan `data`; `true` once the outermost value has closed. */
  feed(data: string): boolean {
    this.parts.push(data)
    for (let index = 0; index < data.length; index++) {
      const code = data.charCodeAt(index)
      if (this.inString) {
        if (this.escape) this.escape = false
        else if (code === BACKSLASH) this.escape = true
        else if (code === QUOTE) this.inString = false
      } else if (code === QUOTE) {
        this.inString = true
      } else if (code === OPEN_BRACE || code === OPEN_BRACKET) {
        this.depth++
      } else if ((code === CLOSE_BRACE || code === CLOSE_BRACKET) && --this.depth <= 0) {
        return true
      }
    }
    return false
  }
}

/** Joins the frames of each rich channel into whole payloads, in the order they complete. @internal */
export class RichFrameJoiner {
  private readonly pending = new Map<string, Pending>()

  /** Add one frame of a rich channel; returns the payloads it completes. */
  push(channel: string, data: string): RichPayload[] {
    let pending = this.pending.get(channel)
    if (pending === undefined) {
      if (data === '') return []
      if (!/^[ \t\r\n]*\{/.test(data)) return [[channel, data]]
      pending = new Pending()
      this.pending.set(channel, pending)
    }
    if (!pending.feed(data)) return []
    this.pending.delete(channel)
    return [[channel, pending.parts.join('')]]
  }

  /** The payloads still incomplete (the log ended, or lost frames). */
  flush(): RichPayload[] {
    const flushed: RichPayload[] = [...this.pending].map(([channel, pending]) => [channel, pending.parts.join('')])
    this.pending.clear()
    return flushed
  }
}

/** The warning for a rich payload that is not valid JSON (the same text in every SDK). @internal */
export function droppedPayloadMessage(channel: string, payload: string, processId: string): string {
  const size = new TextEncoder().encode(payload).length
  return `interpreter output dropped: a ${channel} payload of ${size} bytes from process ${processId} is not valid JSON (cut short or unreadable)`
}

const runtime: typeof globalThis = globalThis

/** Report a dropped rich payload through the runtime's warning channel, where it has one. @internal */
export function warnDroppedPayload(channel: string, payload: string, processId: string): void {
  // oxlint-disable-next-line anti-slop/no-runtime-typeof -- Node's warning API is optional in supported browser runtimes.
  if (typeof runtime.process?.emitWarning === 'function') {
    runtime.process.emitWarning(droppedPayloadMessage(channel, payload, processId), { code: 'DAYTONA_INTERPRETER_OUTPUT_DROPPED' })
  }
}
