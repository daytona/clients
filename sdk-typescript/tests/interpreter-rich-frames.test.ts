/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// A rich output the sandbox splits across log frames comes back whole.
// Shared with the Python SDK's test_interpreter_rich_frames.py and the Go
// SDK's run_code_rich_frames_test.go.

import { InterpreterService } from '../src/v2/Interpreter'
import { INTERNAL } from '../src/v2/internal'
import { RichFrameJoiner } from '../src/v2/richFrames'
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

async function run(frames: readonly Frame[]): Promise<InterpreterResult> {
  const page: toolbox.ProcessLogsResponse = {
    frames: frames.map(([channel, data], index) => ({ cursor: String(index + 1), channel, data, timestamp: 1 })),
    nextCursor: String(frames.length),
    truncatedHead: false,
    eof: true,
  }
  const transport = {
    get: jest.fn().mockResolvedValueOnce({ reason: 'exited', exitCode: 0 }).mockResolvedValueOnce(page),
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

  it('drop a payload whose head is gone with a warning and keep the next output', async () => {
    const lost = split('display', display(png(200_000)))
    const kept = png(100_000)

    const result = await run([...lost.slice(2), ...split('display', display(kept))])

    expect(result.results.map((output) => output.png)).toEqual([kept])
    expect(warnings).toHaveLength(lost.length - 2)
    for (const warning of warnings) {
      expect(warning).toMatch(/^interpreter output dropped: a display payload of \d+ bytes from process proc-1 is not valid JSON \(cut short or unreadable\)$/)
    }
  })

  it('drop a payload cut short by the end of the log with a warning', async () => {
    const frames = split('display', display(png(100_000)))
    const keptBytes = frames.slice(0, -1).reduce((total, [, data]) => total + new TextEncoder().encode(data).length, 0)

    const result = await run([['execute_result', '{"text/plain":"1"}'], ...frames.slice(0, -1)])

    expect(result.results.map((output) => output.text)).toEqual(['1'])
    expect(warnings).toEqual([
      `interpreter output dropped: a display payload of ${keptBytes} bytes from process proc-1 is not valid JSON (cut short or unreadable)`,
    ])
  })

  it('warn for a payload that is not JSON and stay silent for a value that is not an object', async () => {
    expect((await run([['display', 'not-json'], ['display', 'null'], ['display', '[1]']])).results).toEqual([])
    expect(warnings).toEqual([
      'interpreter output dropped: a display payload of 8 bytes from process proc-1 is not valid JSON (cut short or unreadable)',
    ])

    warnings.length = 0
    expect((await run([['display', 'null'], ['display', ''], ['execute_result', '5']])).results).toEqual([])
    expect(warnings).toEqual([])
  })

  it('are joined per channel, in the order they complete', () => {
    const joiner = new RichFrameJoiner()
    expect(joiner.push('display', '{"a":"x')).toEqual([])
    expect(joiner.push('error', '{"ename":')).toEqual([])
    expect(joiner.push('display', '\\""}')).toEqual([['display', '{"a":"x\\""}']])
    expect(joiner.push('display', '  ')).toEqual([['display', '  ']])
    expect(joiner.flush()).toEqual([['error', '{"ename":']])
    expect(joiner.flush()).toEqual([])
  })
})
