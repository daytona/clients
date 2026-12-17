/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// A rich output the sandbox splits across log frames comes back whole.
// Shared with the Python SDK's test_interpreter_rich_frames.py and the Go
// SDK's run_code_rich_frames_test.go.

import { InterpreterService } from '../src/v2/Interpreter'
import { INTERNAL } from '../src/v2/internal'
import { MAX_RESYNC_CANDIDATES, RichFrameJoiner } from '../src/v2/richFrames'
import type { InterpreterResult } from '../src/v2/types'
import type * as toolbox from '../src/v2/gen/toolbox-types'

// The sandbox's log frame size: a larger payload is split into frames of this
// many bytes, and a character cut at a boundary moves to the next frame.
const FRAME_BYTES = 65536

type Frame = readonly [channel: string, data: string]

function processWire(): toolbox.ProcessDto {
  return {
    id: 'proc-1', kind: 'code', state: 'running', cwd: '/', stdin: 'closed', keepLogs: 'on_exit_ttl',
    createdAt: '2026-01-01T00:00:00Z', truncatedHead: false, system: false, language: 'python',
  }
}

/** Frames as the sandbox writes them: byte chunks, read as text. */
function split(channel: string, payload: string): Frame[] {
  const raw = new TextEncoder().encode(payload)
  const decoder = new TextDecoder()
  const frames: Frame[] = []
  for (let start = 0; start < raw.length; start += FRAME_BYTES) {
    frames.push([channel, decoder.decode(raw.subarray(start, start + FRAME_BYTES), { stream: true })])
  }
  return frames
}

/**
 * Run against a log of `frames`, read in pages of `pageSize` frames (one page
 * by default); `truncatedHead`: retention removed the log's head, which every
 * page reports.
 */
async function run(frames: readonly Frame[], options: { truncatedHead?: boolean; pageSize?: number } = {}): Promise<InterpreterResult> {
  const size = options.pageSize ?? Math.max(frames.length, 1)
  const get = jest.fn().mockResolvedValueOnce({ reason: 'exited', exitCode: 0 })
  const chunks = Math.max(Math.ceil(frames.length / size), 1)
  for (let number = 0; number < chunks; number++) {
    const items = frames.slice(number * size, (number + 1) * size)
    const first = number * size + 1
    const page: toolbox.ProcessLogsResponse = {
      frames: items.map(([channel, data], index) => ({ cursor: String(first + index), channel, data, timestamp: 1 })),
      nextCursor: String(first + items.length - 1),
      truncatedHead: options.truncatedHead ?? false,
      eof: number === chunks - 1,
    }
    get.mockResolvedValueOnce(page)
  }
  const transport = {
    get,
    post: jest.fn().mockResolvedValue(processWire()),
    delete: jest.fn().mockResolvedValue({}),
  }
  return await new InterpreterService(INTERNAL, transport as never, 'sbx').run('plot()')
}

function png(size: number): string {
  return Buffer.from(Array.from({ length: size }, (_, index) => index % 251)).toString('base64')
}

function display(image: string, text = '<Figure>'): string {
  return JSON.stringify({ 'image/png': image, 'text/plain': text })
}

function bytes(frames: readonly Frame[]): number {
  return frames.reduce((total, [, data]) => total + new TextEncoder().encode(data).length, 0)
}

function dropped(size: number, channel = 'display'): string {
  return `interpreter output dropped: ${size} bytes on channel ${channel} from process proc-1 (cut short, larger than 32 MiB, or not an output object)`
}

let warnings: string[]
let emitWarning: jest.SpyInstance

beforeEach(() => {
  warnings = []
  emitWarning = jest.spyOn(process, 'emitWarning').mockImplementation(((message: string | Error, options?: { code?: string }) => {
    expect(options?.code).toBe('DAYTONA_INTERPRETER_OUTPUT_DROPPED')
    warnings.push(String(message))
  }) as typeof process.emitWarning)
})

afterEach(() => emitWarning.mockRestore())

describe('interpreter rich outputs split across log frames', () => {
  it.each([64 * 1024, 128 * 1024, 1024 * 1024])('come back as one result (%i bytes of image)', async (size) => {
    const image = png(size)
    const frames = split('display', display(image))
    expect(frames.length).toBeGreaterThan(1)

    const result = await run([...frames, ['execute_result', '{"text/plain":"42"}']])

    expect(result.results.map((output) => output.png)).toEqual([image, undefined])
    expect(result.results.map((output) => output.text)).toEqual(['<Figure>', '42'])
    expect(result.results.map((output) => output.isMainResult)).toEqual([false, true])
    expect(warnings).toEqual([])
  })

  it('are not ended by brackets, quotes, escapes or wide characters inside strings', async () => {
    const text = ('{"a": [1, "}"]} \\" \\\\ ' + '\u00e9\u4e2d\u{1f600}').repeat(9000)
    const frames = split('execute_result', JSON.stringify({ 'text/plain': text, 'application/json': { k: [text.slice(0, 100)] } }))
    expect(frames.length).toBeGreaterThan(2)

    const result = await run(frames)

    expect(result.results).toHaveLength(1)
    expect(result.results[0].text).toBe(text)
    expect(result.results[0].json).toEqual({ k: [text.slice(0, 100)] })
  })

  it('stay separate when several follow each other on one channel', async () => {
    const first = png(70_000)
    const second = png(200_000)
    // An output that fills its frames exactly is followed by another one.
    const exact = display(png(10), 'x'.repeat(FRAME_BYTES * 2 - display(png(10), '').length))
    expect(new TextEncoder().encode(exact).length).toBe(FRAME_BYTES * 2)

    const result = await run([...split('display', display(first)), ...split('display', exact), ...split('display', display(second))])

    expect(result.results.map((output) => output.png)).toEqual([first, png(10), second])
  })

  it('survive frames of other channels between their pieces', async () => {
    const image = png(150_000)
    const [first, second, ...rest] = split('display', display(image))

    const result = await run([first, ['stdout', 'a\n'], second, ['stderr', 'b\n'], ...rest])

    expect(result.results.map((output) => output.png)).toEqual([image])
    expect(result.logs).toEqual({ stdout: 'a\n', stderr: 'b\n' })
  })

  it('include an error, which becomes the run error', async () => {
    const traceback = Array.from({ length: 200 }, () => `line ${'x'.repeat(1000)}`)

    const result = await run(split('error', JSON.stringify({ ename: 'ValueError', evalue: 'big', traceback })))

    expect(result.error).toEqual({ name: 'ValueError', value: 'big', traceback })
  })

  it('drop a payload whose head is gone with one warning and keep the next output', async () => {
    const lost = split('display', display(png(200_000)))
    const kept = png(100_000)
    const lostBytes = bytes(lost.slice(2))

    const result = await run([...lost.slice(2), ...split('display', display(kept))], { truncatedHead: true })

    expect(result.results.map((output) => output.png)).toEqual([kept])
    expect(warnings).toEqual([dropped(lostBytes)])
  })

  it('do not let a tail that starts with a brace inside a string swallow the outputs after it', async () => {
    // The surviving tail starts at a `{` inside a string and has an odd number
    // of quotes: read as a head, every later output would be inside a string.
    const result = await run(
      [['display', '{ unbalanced brace in text"}'], ...[0, 1, 2].map((index): Frame => ['display', `{"text/plain":"ok${index}"}`])],
      { truncatedHead: true },
    )

    expect(result.results.map((output) => output.text)).toEqual(['ok0', 'ok1', 'ok2'])
    expect(warnings).toEqual([dropped(28)])
  })

  it('after a gap, find a split output behind a brace tail and keep one with braces at its frame starts whole', async () => {
    const first = display(png(150_000))
    // Every frame of this one but the first starts with `{` inside its text.
    const head = '{"text/html":"'
    const html = 'y'.repeat(FRAME_BYTES - head.length) + ('{' + 'x'.repeat(FRAME_BYTES - 1)).repeat(2) + '{tail}'
    const styled = split('display', JSON.stringify({ 'text/html': html }))
    expect(styled.slice(1).every(([, data]) => data.startsWith('{'))).toBe(true)

    const result = await run([['display', '{"text/html":"a{"'], ...split('display', first), ...styled], { truncatedHead: true })

    expect(result.results.map((output) => output.png)).toEqual([JSON.parse(first)['image/png'], undefined])
    expect(result.results[1].html).toBe(html)
    expect(warnings).toHaveLength(1)
  })

  it('stay whole across pages of a log whose head is gone', async () => {
    const lost = split('display', display(png(200_000)))
    const kept = png(300_000)

    const result = await run([...lost.slice(1), ...split('display', display(kept))], { truncatedHead: true, pageSize: 2 })

    expect(result.results.map((output) => output.png)).toEqual([kept])
    expect(warnings).toHaveLength(1)
  })

  it('drop a payload cut short by the end of the log with a warning', async () => {
    const frames = split('display', display(png(100_000)))

    const result = await run([['execute_result', '{"text/plain":"1"}'], ...frames.slice(0, -1)])

    expect(result.results.map((output) => output.text)).toEqual(['1'])
    expect(warnings).toEqual([dropped(bytes(frames.slice(0, -1)))])
  })

  it('warn for a payload that is not an output object and skip an empty frame', async () => {
    const result = await run([['display', 'not-json'], ['display', 'null'], ['display', ''], ['execute_result', '[1]'], ['error', '5']])

    expect(result.results).toEqual([])
    expect(result.error).toBeUndefined()
    expect(warnings).toEqual([dropped(8), dropped(4), dropped(3, 'execute_result'), dropped(1, 'error')])
  })

  it('are joined per channel, in the order they complete', () => {
    const joiner = new RichFrameJoiner()
    expect(joiner.push('display', '{"a":"x')).toEqual([])
    expect(joiner.push('error', '{"ename":')).toEqual([])
    expect(joiner.push('display', '\\""}')).toEqual([['display', '{"a":"x\\""}', false]])
    expect(joiner.push('display', '  ')).toEqual([['display', '  ', false]])
    expect(joiner.flush()).toEqual([['error', '{"ename":', true]])
    expect(joiner.flush()).toEqual([])
  })

  it('drop a payload past the size limit and resynchronize the channel', () => {
    const joiner = new RichFrameJoiner(10)
    expect(joiner.push('display', '{"a":"')).toEqual([])
    expect(joiner.push('display', 'xxxxxx')).toEqual([['display', '{"a":"xxxxxx', true]])
    // Out of step: a tail starting with `{` is a candidate, not a payload,
    // until a frame completes as JSON.
    expect(joiner.push('display', '{"}')).toEqual([])
    expect(joiner.push('display', '{"b":1}')).toEqual([['display', '{"}', true], ['display', '{"b":1}', false]])
    expect(joiner.push('display', '{"c":"')).toEqual([])
    expect(joiner.flush()).toEqual([['display', '{"c":"', true]])
  })

  it('drop a payload that ends past the size limit, whichever frame crosses it', () => {
    const joiner = new RichFrameJoiner(10)
    // Crossing the limit on its last frame: dropped, and the channel stays in step.
    expect(joiner.push('display', '{"a":"')).toEqual([])
    expect(joiner.push('display', 'xxxx"}')).toEqual([['display', '{"a":"xxxx"}', true]])
    expect(joiner.push('display', '{"b":1}')).toEqual([['display', '{"b":1}', false]])
    // The same after a gap, on the frame that puts the channel back in step.
    expect(joiner.gap()).toEqual([])
    expect(joiner.push('display', '{"c":"')).toEqual([])
    expect(joiner.push('display', 'xxxx"}')).toEqual([['display', '{"c":"xxxx"}', true]])
    expect(joiner.push('display', '{"d":1}')).toEqual([['display', '{"d":1}', false]])
  })

  it('drop the oldest candidate after a gap when a new one passes the limit', () => {
    const joiner = new RichFrameJoiner()
    joiner.gap()
    const head = '{"k":'
    for (let index = 0; index < MAX_RESYNC_CANDIDATES; index++) expect(joiner.push('display', head)).toEqual([])
    // One more candidate than the limit: the oldest frame cannot be a payload
    // any more and is dropped.
    expect(joiner.push('display', head)).toEqual([['display', head, true]])
    expect(joiner.push('display', '{"z":1}')).toEqual([
      ['display', head.repeat(MAX_RESYNC_CANDIDATES), true],
      ['display', '{"z":1}', false],
    ])
  })

  it('put a channel out of step when a payload closes before its frame ends', () => {
    const joiner = new RichFrameJoiner()
    expect(joiner.push('error', '{"a":1} {"b"')).toEqual([['error', '{"a":1} {"b"', true]])
    expect(joiner.push('error', 'tail')).toEqual([])
    expect(joiner.push('error', '{"c":2}')).toEqual([['error', 'tail', true], ['error', '{"c":2}', false]])
    expect(joiner.push('error', '  ')).toEqual([['error', '  ', false]])
  })

  it('drop the open payloads at a gap and resynchronize every channel', () => {
    const joiner = new RichFrameJoiner()
    expect(joiner.push('display', '{"a":"x')).toEqual([])
    expect(joiner.gap()).toEqual([['display', '{"a":"x', true]])
    expect(joiner.push('execute_result', 'rest of it')).toEqual([])
    expect(joiner.push('execute_result', '{"b":2}')).toEqual([['execute_result', 'rest of it', true], ['execute_result', '{"b":2}', false]])
    expect(joiner.push('display', '{"c":3}')).toEqual([['display', '{"c":3}', false]])
  })
})
