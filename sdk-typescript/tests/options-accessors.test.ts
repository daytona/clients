/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Options given as a class instance keep their accessors on the prototype,
// where they are not enumerable: an object spread, a rest pattern or
// JSON.stringify of the caller's object would drop them. Every option is read
// through the object (prototype getters included), as the key check reads it.

import { mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { ComputerUseService } from '../src/v2/ComputerUse'
import type { ComputerUseTransport } from '../src/v2/ComputerUse'
import { FileSystemService } from '../src/v2/FileSystem'
import { ProcessService, PtyService } from '../src/v2/Process'
import { ConnectionError, DaytonaError, ImageBuildFailedError } from '../src/v2/errors/DaytonaError'
import { HttpTransport } from '../src/v2/http'
import { INTERNAL } from '../src/v2/internal'

const STOP = new Error('request captured')

class ProcessOptions {
  get cwd(): string { return '/work' }
  get name(): string { return 'job' }
}

class SessionCommandOptions {
  get name(): string { return 'job' }
  get executionTimeoutSeconds(): number { return 2 }
}

function processServices(): { readonly post: jest.SpyInstance; readonly process: ProcessService; readonly pty: PtyService } {
  const transport = new HttpTransport('http://toolbox.invalid')
  const post = jest.spyOn(transport, 'post').mockRejectedValue(STOP)
  const process = new ProcessService(INTERNAL, transport, 'sbx')
  return { post, process, pty: new PtyService(INTERNAL, process, transport) }
}

describe('class-instance options', () => {
  afterEach(() => jest.restoreAllMocks())

  const inSandbox = { cwd: '/work', name: 'job' }
  const inSession = { name: 'job', timeoutMs: 2000 }
  it.each<[string, (s: ReturnType<typeof processServices>) => Promise<unknown>, Record<string, unknown>]>([
    ['process.start', (s) => s.process.start('ls', new ProcessOptions()), inSandbox],
    ['process.run', (s) => s.process.run('ls', new ProcessOptions()), inSandbox],
    ['process.createSession', (s) => s.process.createSession(new ProcessOptions()), inSandbox],
    ['pty.start', (s) => s.pty.start('bash', new ProcessOptions()), inSandbox],
    ['session.start', (s) => s.process.connectSession('s').start('ls', new SessionCommandOptions()), inSession],
    ['session.run', (s) => s.process.connectSession('s').run('ls', new SessionCommandOptions()), inSession],
  ])('%s sends getter options', async (_name, call, expected) => {
    const s = processServices()
    await expect(call(s)).rejects.toBe(STOP)
    expect(s.post.mock.calls[0]?.[1]).toMatchObject(expected)
  })

  it('process.start and a computer-use request send inherited options', async () => {
    const s = processServices()
    await expect(s.process.start('ls', Object.create({ cwd: '/work' }) as object)).rejects.toBe(STOP)
    expect(s.post.mock.calls[0]?.[1]).toMatchObject({ cwd: '/work' })
    const post = jest.fn().mockRejectedValue(STOP)
    const computerUse = new ComputerUseService(INTERNAL, { get: jest.fn(), post, delete: jest.fn(), getBytes: jest.fn() })
    await expect(computerUse.mouse.move(Object.create({ x: 5, y: 6 }) as never)).rejects.toBe(STOP)
    expect(JSON.parse(JSON.stringify(post.mock.calls[0]?.[1]))).toEqual({ x: 5, y: 6 })
  })

  it('computer-use requests send getter fields', async () => {
    const post = jest.fn().mockRejectedValue(STOP)
    const transport: ComputerUseTransport = { get: jest.fn(), post, delete: jest.fn(), getBytes: jest.fn() }
    const computerUse = new ComputerUseService(INTERNAL, transport)
    class Point {
      get x(): number { return 3 }
      get y(): number { return 4 }
    }
    class Recording {
      get label(): string { return 'demo' }
    }
    await expect(computerUse.mouse.move(new Point())).rejects.toBe(STOP)
    await expect(computerUse.recording.start(new Recording())).rejects.toBe(STOP)
    expect(JSON.parse(JSON.stringify(post.mock.calls[0]?.[1]))).toEqual({ x: 3, y: 4 })
    expect(JSON.parse(JSON.stringify(post.mock.calls[1]?.[1]))).toEqual({ label: 'demo' })
  })

  it('uploadFile streams its body under a getter signal', async () => {
    const dir = await mkdtemp(join(tmpdir(), 'daytona-accessors-'))
    try {
      const local = join(dir, 'a.txt')
      await writeFile(local, 'a')
      const transport = new HttpTransport('http://toolbox.invalid')
      const abort = new AbortController()
      let read: Promise<unknown> = Promise.resolve()
      const fetch = jest.spyOn(transport, 'fetch').mockImplementation((_path, init) => {
        const body = (init as { bodyFactory: () => ReadableStream<Uint8Array> }).bodyFactory()
        abort.abort()
        read = body.getReader().read()
        return Promise.reject(STOP)
      })
      class UploadOptions {
        get atomic(): boolean { return true }
        get signal(): AbortSignal { return abort.signal }
      }
      await expect(new FileSystemService(INTERNAL, transport).uploadFile(local, '/a.txt', new UploadOptions())).rejects.toMatchObject({ code: 'REQUEST_CANCELLED' })
      expect(String(fetch.mock.calls[0]?.[0])).toContain('atomic=true')
      // The body checks the caller's signal before each chunk: cancelled, it sends nothing.
      await expect(read).rejects.toMatchObject({ code: 'REQUEST_CANCELLED' })
    } finally {
      await rm(dir, { recursive: true, force: true })
    }
  })

  it('error options read getter fields, each once', () => {
    let reads = 0
    class Options {
      get statusCode(): number { reads++; return 503 }
      get code(): string { return 'UNAVAILABLE' }
      get imageId(): string { return 'img' }
    }
    expect(new DaytonaError('x', new Options())).toMatchObject({ statusCode: 503, code: 'UNAVAILABLE' })
    expect(reads).toBe(1)
    expect(new ConnectionError('x', new Options())).toMatchObject({ statusCode: 503, code: 'UNAVAILABLE', source: 'SDK' })
    expect(new ImageBuildFailedError('x', new Options())).toMatchObject({ statusCode: 503, imageId: 'img' })
  })
})
