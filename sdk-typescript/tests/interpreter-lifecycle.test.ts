/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// How the SDK follows an interpreter context's lifecycle in the sandbox: a
// context fixes its working directory, an ended context is SESSION_ENDED, and
// an interrupted run is waited for past the sandbox's kernel kill grace.

import { InterpreterService } from '../src/v2/Interpreter'
import { INTERNAL } from '../src/v2/internal'
import {
  DaytonaError,
  GoneError,
  KernelUnavailableError,
  SessionEndedError,
  UnsupportedOperationError,
  createDaytonaError,
} from '../src/v2/errors/DaytonaError'
import type * as toolbox from '../src/v2/gen/toolbox-types'

const CONTEXT_ENDED = 'interpreter context "ctx-1" has ended: its kernel exited and its state is lost; delete it and create a new one'

function processWire(id = 'proc-1'): toolbox.ProcessDto {
  return {
    id, kind: 'code', state: 'running', cwd: '/', stdin: 'closed', keepLogs: 'on_exit_ttl',
    createdAt: '2026-01-01T00:00:00Z', truncatedHead: false, system: false, language: 'python',
  }
}

function frame(cursor: string, channel: string, data: string): toolbox.LogFrameDto {
  return { cursor, channel, data, timestamp: 1 }
}

function page(frames: toolbox.LogFrameDto[]): toolbox.ProcessLogsResponse {
  return { frames, nextCursor: String(frames.length), truncatedHead: false, eof: true }
}

const SESSION: toolbox.SessionDto = {
  id: 'isolated-1', kernel: 'python', kernelProcessId: 'k', cwd: '/work', createdAt: '2026-01-01T00:00:00Z', active: true, processIds: [],
}

type RequestBody = toolbox.CreateProcessRequest | toolbox.CreateSessionRequest
type RequestConfig = { readonly timeout?: number; readonly signal?: AbortSignal }

function service(waits: toolbox.ExitResult[], frames: toolbox.LogFrameDto[]) {
  const transport = {
    get: jest.fn(async (path: string, _config?: RequestConfig) => {
      if (path.includes('/logs')) return page(frames)
      if (path.includes('/wait')) return waits.shift() ?? { reason: 'timed_out' }
      return processWire()
    }),
    post: jest.fn(async (path: string, _body?: RequestBody, _config?: RequestConfig) => (path === '/sessions' ? SESSION : path.endsWith('/signals') ? undefined : processWire())),
    delete: jest.fn().mockResolvedValue({}),
  }
  return { transport, interpreter: new InterpreterService(INTERNAL, transport as never, 'sbx') }
}

async function rejection(run: Promise<unknown>): Promise<DaytonaError> {
  try {
    await run
  } catch (error) {
    if (error instanceof DaytonaError) return error
    throw error
  }
  throw new Error('the run did not throw')
}

describe('a run queued in an explicit context that ended', () => {
  it.each([CONTEXT_ENDED, 'session ctx-1 was deleted'])('throws SessionEndedError for %s', async (reason) => {
    const { interpreter } = service([{ reason: 'failed' }], [frame('1', 'setup', `code run failed: ${reason}\n`)])

    const error = await rejection(interpreter.connectContext('ctx-1', 'python').run('print(1)'))

    expect(error).toBeInstanceOf(SessionEndedError)
    expect(error).toBeInstanceOf(GoneError)
    expect(error).not.toBeInstanceOf(KernelUnavailableError)
    expect(error).toMatchObject({ statusCode: 410, code: 'SESSION_ENDED', source: 'SDK' })
    expect(error.message).toContain(reason)
    expect(error.message).toContain('proc-1')
  })

  it('keeps KernelUnavailableError when only an earlier line mentions an ended context', async () => {
    const { interpreter } = service([{ reason: 'failed' }], [
      frame('1', 'setup', `note: ${CONTEXT_ENDED}\n`),
      frame('2', 'setup', 'code run failed: cannot install ipykernel\n'),
    ])

    await expect(interpreter.run('print(1)')).rejects.toBeInstanceOf(KernelUnavailableError)
  })
})

const CWD_FIXED = 'cwd on code executions is fixed when the kernel session is created; create an explicit session for a different cwd'
const ENV_FIXED = 'env on code executions is fixed when the implicit kernel session is created; create an explicit session for a different env'

describe('a run refused for a cwd or env its context does not have', () => {
  // The shared context was created by a concurrent first run after this run
  // was submitted: the sandbox refuses it with a setup line, not a 400.
  it.each([CWD_FIXED, ENV_FIXED])('throws UnsupportedOperationError for %s', async (reason) => {
    const { interpreter } = service([{ reason: 'failed' }], [frame('1', 'setup', `code run failed: ${reason}\n`)])

    const error = await rejection(interpreter.run('print(1)', { cwd: '/elsewhere' }))

    expect(error).toBeInstanceOf(UnsupportedOperationError)
    expect(error).not.toBeInstanceOf(KernelUnavailableError)
    expect(error).toMatchObject({ statusCode: 400, code: 'UNSUPPORTED_OPERATION', source: 'SDK' })
    expect(error.message).toContain(reason)
    expect(error.message).toContain('proc-1')
  })
})

describe('the working directory of a code run', () => {
  it('is set on an isolated run\'s context, not on the run', async () => {
    const { transport, interpreter } = service([{ reason: 'exited', exitCode: 0 }], [])

    await interpreter.run('print(1)', { isolated: true, cwd: '/work' })

    expect(transport.post.mock.calls[0]?.[0]).toBe('/sessions')
    expect(transport.post.mock.calls[0]?.[1]).toMatchObject({ cwd: '/work' })
    expect(transport.post.mock.calls[1]?.[0]).toBe('/processes')
    expect(transport.post.mock.calls[1]?.[1]).toMatchObject({ sessionId: 'isolated-1' })
    expect(transport.post.mock.calls[1]?.[1]).not.toHaveProperty('cwd')
  })

  it('surfaces the sandbox\'s refusal of a directory other than the context\'s', async () => {
    const { transport, interpreter } = service([], [])
    const refusal = createDaytonaError(
      'cwd on code executions is fixed when the kernel session is created; create an explicit session for a different cwd',
      400, 'UNSUPPORTED_OPERATION', 'DAYTONA_DAEMON',
    )
    transport.post.mockRejectedValueOnce(refusal)

    const error = await rejection(interpreter.connectContext('ctx-1', 'python').run('print(1)', { cwd: '/elsewhere' }))

    expect(error).toBeInstanceOf(UnsupportedOperationError)
    expect(error).toMatchObject({ source: 'DAYTONA_DAEMON' })
    expect(error.message).toContain('cwd on code executions is fixed')
    expect(transport.post).toHaveBeenCalledTimes(1)
    expect(transport.post.mock.calls[0]?.[1]).toMatchObject({ cwd: '/elsewhere', sessionId: 'ctx-1' })
  })
})

describe('an interrupted run', () => {
  it('is waited for longer than the sandbox\'s 10 s kernel kill grace', async () => {
    jest.useFakeTimers()
    try {
      const { transport, interpreter } = service([{ reason: 'timed_out' }, { reason: 'signaled', signal: 'SIGINT' }], [])
      transport.post.mockImplementationOnce(async () => {
        jest.advanceTimersByTime(10)
        return processWire()
      })

      const result = await interpreter.run('while True: pass', { timeoutSeconds: 0.01 })

      expect(result.process).toMatchObject({ reason: 'signaled', signal: 'INT' })
      expect(transport.post.mock.calls[1]?.[0]).toBe('/processes/proc-1/signals')
      const waits = transport.get.mock.calls.map((call) => call[0]).filter((path) => path.includes('/wait'))
      expect(waits.at(-1)).toBe('/processes/proc-1/wait?timeoutMs=15000')
    } finally {
      jest.useRealTimers()
    }
  })
})
