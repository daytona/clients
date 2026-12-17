/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * Rejoins the interpreter's rich payloads that the sandbox splits across log
 * frames (as Python's `_rich_frames.py`). The sandbox writes each `display`,
 * `execute_result` and `error` payload as one compact JSON object, and splits
 * one larger than a log frame into consecutive frames of the same channel;
 * read frame by frame, such a payload is never valid JSON. A frame that starts
 * an object (`{"` or `{}`, JSON whitespace allowed) opens a payload, which is
 * complete once its outermost object closes (brackets inside JSON strings do
 * not count). Any other frame while nothing on its channel is open passes
 * through on its own. The consumer decodes every payload; one that is not an
 * output object was cut short or is unreadable.
 *
 * A log read from its start is in step with the payloads: its first frame on a
 * channel starts one. After a gap (the log's head was removed by retention:
 * `gap()`), a channel is out of step until a payload completes on it: a
 * surviving frame may be the tail of a payload whose head is gone, and a tail
 * can begin at a nested object. Each frame that starts an object is then a
 * candidate, and the oldest candidate that closes at the end of a frame as
 * valid JSON puts the channel back in step; the frames before it are one
 * dropped payload. At most `MAX_RESYNC_CANDIDATES` candidates are kept per
 * channel (a new one drops the oldest), so every frame is scanned a bounded
 * number of times. A payload that closes before the end of its frame, or grows
 * past `MAX_PAYLOAD_BYTES` (twice the largest output the sandbox writes), is
 * dropped too, and leaves its channel out of step; one that ends with its frame
 * past that size is dropped and leaves its channel in step.
 *
 * Every payload the joiner returns says whether the joiner dropped it; the
 * consumer decodes the others.
 *
 * @internal
 */

export const RICH_CHANNELS: ReadonlySet<string> = new Set(['display', 'execute_result', 'error'])

/** The largest payload kept open, in bytes. @internal */
export const MAX_PAYLOAD_BYTES = 32 * 1024 * 1024

/** The most resynchronization candidates kept per channel. @internal */
export const MAX_RESYNC_CANDIDATES = 8

/**
 * One payload of a rich channel: its channel, its text, and whether the joiner
 * left it out (cut short, past `MAX_PAYLOAD_BYTES`, or frames that cannot be
 * one). @internal
 */
export type RichPayload = readonly [channel: string, payload: string, dropped: boolean]

const HEAD = /^[ \t\r\n]*\{[ \t\r\n]*(?:["}]|$)/
const TRAILING_WHITESPACE = /^[ \t\r\n]*$/

const QUOTE = 0x22
const BACKSLASH = 0x5c
const OPEN_BRACE = 0x7b
const CLOSE_BRACE = 0x7d
const OPEN_BRACKET = 0x5b
const CLOSE_BRACKET = 0x5d

const encoder = new TextEncoder()

/** The scan of one possible payload, from the frame at `start`. */
class Candidate {
  size = 0
  private depth = 0
  private inString = false
  private escape = false

  constructor(public start: number) {}

  /** Scan `data`; the index just past the close of the outermost value, `-1` while it is open. */
  feed(data: string, size: number): number {
    this.size += size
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
        return index + 1
      }
    }
    return -1
  }
}

class Channel {
  frames: string[] = []
  candidates: Candidate[] = []
  size = 0
}

/** A value closed at `end` ends the frame: a payload is never followed by anything else in its last frame. */
function endsFrame(data: string, end: number): boolean {
  return TRAILING_WHITESPACE.test(data.slice(end))
}

function isJson(payload: string): boolean {
  try {
    JSON.parse(payload)
    return true
  } catch {
    return false
  }
}

/** Joins the frames of each rich channel into whole payloads, in the order they complete. @internal */
export class RichFrameJoiner {
  private readonly open = new Map<string, Channel>()
  private outOfStep = new Set<string>()

  constructor(private readonly maxPayloadBytes: number = MAX_PAYLOAD_BYTES) {}

  /** Add one frame of a rich channel; returns the payloads it completes or drops. */
  push(channel: string, data: string): RichPayload[] {
    if (data === '') return []
    let state = this.open.get(channel)
    const outOfStep = this.outOfStep.has(channel)
    const head = HEAD.test(data)
    if (state === undefined) {
      if (!head && !outOfStep) return [[channel, data, false]]
      state = new Channel()
      this.open.set(channel, state)
    }
    const size = encoder.encode(data).length
    state.frames.push(data)
    state.size += size
    if (head && (outOfStep || state.candidates.length === 0)) {
      state.candidates.push(new Candidate(state.frames.length - 1))
      if (state.candidates.length > MAX_RESYNC_CANDIDATES) state.candidates.shift()
    }
    const closes = state.candidates.map((candidate) => [candidate, candidate.feed(data, size)] as const)
    if (!outOfStep) return this.inStep(channel, state, data, closes[0]?.[1] ?? -1)
    return this.resync(channel, state, data, closes)
  }

  private inStep(channel: string, state: Channel, data: string, end: number): RichPayload[] {
    if (end < 0 && state.size <= this.maxPayloadBytes) return []
    this.open.delete(channel)
    const endsWithFrame = end >= 0 && endsFrame(data, end)
    // Grown past any real payload, or closed before the frame ends: the
    // frames that follow may be the rest of something else.
    if (!endsWithFrame) this.outOfStep.add(channel)
    return [[channel, state.frames.join(''), !endsWithFrame || state.size > this.maxPayloadBytes]]
  }

  private resync(channel: string, state: Channel, data: string, closes: ReadonlyArray<readonly [Candidate, number]>): RichPayload[] {
    const payloads: RichPayload[] = []
    for (const [candidate, end] of closes) {
      if (end < 0) continue
      state.candidates.splice(state.candidates.indexOf(candidate), 1)
      if (!endsFrame(data, end)) continue
      const payload = state.frames.slice(candidate.start).join('')
      if (!isJson(payload)) continue
      this.open.delete(channel)
      this.outOfStep.delete(channel)
      if (candidate.start > 0) payloads.push([channel, state.frames.slice(0, candidate.start).join(''), true])
      payloads.push([channel, payload, candidate.size > this.maxPayloadBytes])
      return payloads
    }
    state.candidates = state.candidates.filter((candidate) => candidate.size <= this.maxPayloadBytes)
    const first = state.candidates[0]
    if (first !== undefined) {
      if (first.start > 0) {
        const shift = first.start
        payloads.push([channel, state.frames.slice(0, shift).join(''), true])
        state.frames = state.frames.slice(shift)
        state.size = first.size
        for (const candidate of state.candidates) candidate.start -= shift
      }
    } else if (state.size > this.maxPayloadBytes) {
      this.open.delete(channel)
      payloads.push([channel, state.frames.join(''), true])
    }
    return payloads
  }

  /**
   * Retention removed frames before the next one: the payloads still open
   * cannot complete (returned, dropped), and every channel is out of step
   * until a payload completes on it.
   */
  gap(): RichPayload[] {
    const dropped = this.flush()
    this.outOfStep = new Set(RICH_CHANNELS)
    return dropped
  }

  /** The payloads still incomplete (the log ended, or lost frames), all dropped. */
  flush(): RichPayload[] {
    const flushed: RichPayload[] = [...this.open].map(([channel, state]) => [channel, state.frames.join(''), true])
    this.open.clear()
    return flushed
  }
}

/**
 * The warning for a rich payload that yields no output or error (the same
 * text in Python and TypeScript; Go logs the same facts as attributes).
 * @internal
 */
export function droppedPayloadMessage(channel: string, payload: string, processId: string): string {
  const size = encoder.encode(payload).length
  return `interpreter output dropped: ${size} bytes on channel ${channel} from process ${processId} (cut short, larger than 32 MiB, or not an output object)`
}

const runtime: typeof globalThis = globalThis

/** Report a dropped rich payload through the runtime's warning channel, where it has one. @internal */
export function warnDroppedPayload(channel: string, payload: string, processId: string): void {
  // oxlint-disable-next-line anti-slop/no-runtime-typeof -- Node's warning API is optional in supported browser runtimes.
  if (typeof runtime.process?.emitWarning === 'function') {
    runtime.process.emitWarning(droppedPayloadMessage(channel, payload, processId), { code: 'DAYTONA_INTERPRETER_OUTPUT_DROPPED' })
  }
}
