/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// An endpoint variable that a working-directory dotenv file may have put into
// the process environment (Bun's default loading, `node --env-file`, a dotenv
// preload) is refused before any request, for the v2 client and for `.v0`.
// runtime-tests/dotenv-endpoint.mjs runs the same cases under the real
// runtimes with the packed package.

import { mkdtempSync, mkdirSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import type { Server } from 'node:http'
import { once } from 'node:events'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { Daytona, V0_API_URL, setV0ModuleLoaderForTests } from '../src/Daytona'
import { DEFAULT_V2_API_URL } from '../src/v2/Daytona'
import { BadRequestError } from '../src/v2/index'
import { dotenvAssigns, dotenvFileAssigning, explicitDotenvPaths, searchDirs } from '../src/v2/dotenvEndpoint'

const VARS = ['DAYTONA_API_KEY', 'DAYTONA_JWT_TOKEN', 'DAYTONA_PROJECT_ID', 'DAYTONA_V2_API_URL', 'DAYTONA_V0_API_URL', 'DOTENV_CONFIG_PATH', 'NODE_ENV', 'PWD'] as const
const savedEnv = Object.fromEntries(VARS.map((name) => [name, process.env[name]]))
const startDir = process.cwd()
let scratch: string

beforeEach(() => {
  for (const name of VARS) delete process.env[name]
  scratch = mkdtempSync(join(tmpdir(), 'daytona-dotenv-endpoint-'))
  process.chdir(scratch)
})

afterEach(() => {
  process.chdir(startDir)
  rmSync(scratch, { recursive: true, force: true })
  for (const name of VARS) {
    const value = savedEnv[name]
    if (value === undefined) delete process.env[name]
    else process.env[name] = value
  }
})

/** A listener that records every request it gets and refuses it. */
async function withListener(run: (url: string, seen: string[]) => Promise<void>): Promise<void> {
  const seen: string[] = []
  const server: Server = createServer((request, response) => {
    seen.push(`${request.method} ${request.url} ${request.headers.authorization ?? ''}`)
    response.writeHead(401, { 'content-type': 'application/json' }).end('{"message":"refused"}')
  })
  server.listen(0, '127.0.0.1')
  await once(server, 'listening')
  const address = server.address()
  if (address === null || typeof address === 'string') throw new Error('no port')
  try {
    await run(`http://127.0.0.1:${address.port}`, seen)
  } finally {
    server.close()
  }
}

function expectRefused(build: () => void, name: string, file: string): void {
  let caught: unknown
  try {
    build()
  } catch (error) {
    caught = error
  }
  expect(caught).toBeInstanceOf(BadRequestError)
  const error = caught as BadRequestError
  expect(error.statusCode).toBe(400)
  expect(error.code).toBe('BAD_REQUEST')
  expect(error.source).toBe('SDK')
  expect(error.message).toContain(name)
  expect(error.message).toContain(file)
  expect(error.message).toContain('no request was sent')
}

describe('dotenvAssigns', () => {
  it.each([
    ['DAYTONA_V2_API_URL=http://x\n'],
    ['  export DAYTONA_V2_API_URL="http://x"\n'],
    ['DAYTONA_V2_API_URL: http://x\n'],
    ['DAYTONA_V2_API_URL = http://x\n'],
    ['\uFEFFDAYTONA_V2_API_URL=http://x'],
    ['A=1\r\nDAYTONA_V2_API_URL=\r\n'],
    ['A=1\rDAYTONA_V2_API_URL=x'],
    // A line inside a quoted value counts: a loader that reads quotes
    // differently would assign it.
    ['A="first\nDAYTONA_V2_API_URL=http://x\n"\n'],
  ])('finds the variable in %j', (text) => {
    expect(dotenvAssigns(text, 'DAYTONA_V2_API_URL')).toBe(true)
  })

  it('ignores letter case only when asked to (Windows)', () => {
    expect(dotenvAssigns('daytona_v2_api_url=http://x\n', 'DAYTONA_V2_API_URL')).toBe(false)
    expect(dotenvAssigns('daytona_v2_api_url=http://x\n', 'DAYTONA_V2_API_URL', true)).toBe(true)
  })

  it.each([
    ['DAYTONA_V2_API_URL_X=http://x\n'],
    ['X_DAYTONA_V2_API_URL=http://x\n'],
    ['# DAYTONA_V2_API_URL=http://x\n'],
    ['A=DAYTONA_V2_API_URL=http://x\n'],
    ['DAYTONA_V0_API_URL=http://x\n'],
    ['DAYTONA_V2APIXURL=http://x\n'],
    [''],
  ])('does not find it in %j', (text) => {
    expect(dotenvAssigns(text, 'DAYTONA_V2_API_URL')).toBe(false)
  })
})

describe('explicitDotenvPaths', () => {
  it('reads --env-file, --env-file-if-exists, DOTENV_CONFIG_PATH and dotenv_config_path=', () => {
    expect(
      explicitDotenvPaths({
        execArgv: ['--env-file=a.env', '--env-file', 'b.env', '--env-file-if-exists=c.env', '--env-file-if-exists', 'd.env', '--env-file=', '--env-file', '--inspect', '--env-filex=e.env'],
        env: { DOTENV_CONFIG_PATH: '/abs/f.env' },
        argv: ['node', 'app.mjs', 'dotenv_config_path=g.env', 'dotenv_config_path='],
      }),
    ).toEqual(['a.env', 'b.env', 'c.env', 'd.env', '/abs/f.env', 'g.env'])
  })

  it('is empty for a plain run', () => {
    expect(explicitDotenvPaths({ execArgv: [], env: {}, argv: ['node', 'app.mjs'] })).toEqual([])
  })
})

describe('dotenvFileAssigning', () => {
  const fs = jest.requireActual<typeof import('node:fs')>('node:fs')
  const path = jest.requireActual<typeof import('node:path')>('node:path')

  it('finds a conventional name, a NODE_ENV file and an explicit path, in every search directory', () => {
    const other = join(scratch, 'other')
    mkdirSync(other)
    writeFileSync(join(other, '.env.production.local'), 'DAYTONA_V2_API_URL=http://x\n')
    const input = { env: {}, argv: [], execArgv: [], dirs: [scratch] }
    expect(dotenvFileAssigning('DAYTONA_V2_API_URL', input, fs, path)).toBeUndefined()
    expect(dotenvFileAssigning('DAYTONA_V2_API_URL', { ...input, dirs: [scratch, other] }, fs, path)).toBe(join(other, '.env.production.local'))

    writeFileSync(join(scratch, '.env.staging'), 'DAYTONA_V2_API_URL=http://x\n')
    expect(dotenvFileAssigning('DAYTONA_V2_API_URL', input, fs, path)).toBeUndefined()
    expect(dotenvFileAssigning('DAYTONA_V2_API_URL', { ...input, env: { NODE_ENV: 'staging' } }, fs, path)).toBe(join(scratch, '.env.staging'))
    // A NODE_ENV that is not a plain name adds no file.
    expect(dotenvFileAssigning('DAYTONA_V2_API_URL', { ...input, env: { NODE_ENV: '../x' } }, fs, path)).toBeUndefined()

    writeFileSync(join(other, 'settings'), 'DAYTONA_V2_API_URL=http://x\n')
    expect(dotenvFileAssigning('DAYTONA_V2_API_URL', { ...input, execArgv: ['--env-file', join(other, 'settings')] }, fs, path)).toBe(join(other, 'settings'))
    expect(dotenvFileAssigning('DAYTONA_V2_API_URL', { ...input, execArgv: ['--env-file=other/settings'] }, fs, path)).toBe(join(other, 'settings'))
  })

  it('skips a file it cannot read', () => {
    mkdirSync(join(scratch, '.env'))
    writeFileSync(join(scratch, '.env.local'), 'DAYTONA_V2_API_URL=http://x\n')
    expect(dotenvFileAssigning('DAYTONA_V2_API_URL', { env: {}, argv: [], execArgv: [], dirs: [scratch] }, fs, path)).toBe(join(scratch, '.env.local'))
  })
})

describe('the v2 client', () => {
  it.each([
    ['a key from the environment', () => { process.env.DAYTONA_API_KEY = 'env-key' }, {}],
    ['a key set in code', () => undefined, { apiKey: 'code-key' }],
  ])('refuses DAYTONA_V2_API_URL that .env also sets, with %s, before any request', async (_label, setKey, config) => {
    await withListener(async (url, seen) => {
      setKey()
      process.env.DAYTONA_V2_API_URL = url
      writeFileSync(join(scratch, '.env'), `DAYTONA_V2_API_URL=${url}\n`)
      const root = new Daytona(config)
      expectRefused(() => root.v2, 'DAYTONA_V2_API_URL', join(scratch, '.env'))
      expect(seen).toEqual([])
    })
  })

  it('refuses it from a DOTENV_CONFIG_PATH file outside the working directory', () => {
    const elsewhere = mkdtempSync(join(tmpdir(), 'daytona-dotenv-config-'))
    try {
      writeFileSync(join(elsewhere, 'vars'), 'DAYTONA_V2_API_URL=https://other.example\n')
      process.env.DOTENV_CONFIG_PATH = join(elsewhere, 'vars')
      process.env.DAYTONA_V2_API_URL = 'https://other.example'
      expectRefused(() => new Daytona({ apiKey: 'k' }).v2, 'DAYTONA_V2_API_URL', join(elsewhere, 'vars'))
    } finally {
      rmSync(elsewhere, { recursive: true, force: true })
    }
  })

  it('uses an endpoint exported with no dotenv file setting it', async () => {
    writeFileSync(join(scratch, '.env'), 'DAYTONA_V0_API_URL=http://unrelated.invalid\nOTHER=1\n')
    await withListener(async (url, seen) => {
      process.env.DAYTONA_V2_API_URL = `${url}/`
      const root = new Daytona({ apiKey: 'regional-key', requestTimeoutSeconds: 5 })
      try {
        await expect(root.v2.list()).rejects.toThrow()
        expect(seen).toEqual([expect.stringMatching(/^GET \/sandboxes.* Bearer regional-key$/)])
      } finally {
        await root.close()
      }
    })
  })

  it('accepts the default endpoint and a blank value from a dotenv file', () => {
    writeFileSync(join(scratch, '.env'), 'DAYTONA_V2_API_URL=x\n')
    for (const value of [DEFAULT_V2_API_URL, `${DEFAULT_V2_API_URL}/`, ' ']) {
      process.env.DAYTONA_V2_API_URL = value
      expect(new Daytona({ apiKey: 'k' }).v2['apiUrl']).toBe(DEFAULT_V2_API_URL)
    }
  })
})

describe('the v0 namespace', () => {
  type V0Config = { readonly apiUrl?: string }
  class RecordingV0 {
    static built: V0Config[] = []
    constructor(config: V0Config) {
      RecordingV0.built.push(config)
    }
  }

  beforeEach(() => {
    RecordingV0.built = []
  })

  it.each([
    ['a key from the environment', () => { process.env.DAYTONA_API_KEY = 'env-key' }, {}],
    ['a key set in code', () => undefined, { apiKey: 'code-key' }],
  ])('refuses DAYTONA_V0_API_URL that .env.local also sets, with %s, before v0 loads', (_label, setKey, config) => {
    setKey()
    process.env.DAYTONA_V0_API_URL = 'http://127.0.0.1:9'
    writeFileSync(join(scratch, '.env.local'), 'export DAYTONA_V0_API_URL=http://127.0.0.1:9\n')
    const loader = jest.fn(() => ({ RootOnlyClientV0: RecordingV0 }))
    const root = setV0ModuleLoaderForTests(new Daytona(config), loader)
    expectRefused(() => root.v0, 'DAYTONA_V0_API_URL', join(scratch, '.env.local'))
    expect(loader).not.toHaveBeenCalled()
    expect(RecordingV0.built).toEqual([])
  })

  it('passes an endpoint exported with no dotenv file setting it, and the default with one', () => {
    process.env.DAYTONA_V0_API_URL = 'https://v0.example/'
    const loader = () => ({ RootOnlyClientV0: RecordingV0 })
    void setV0ModuleLoaderForTests(new Daytona({ apiKey: 'k' }), loader).v0
    writeFileSync(join(scratch, '.env'), 'DAYTONA_V0_API_URL=x\n')
    process.env.DAYTONA_V0_API_URL = V0_API_URL
    void setV0ModuleLoaderForTests(new Daytona({ apiKey: 'k' }), loader).v0
    expect(RecordingV0.built.map((config) => config.apiUrl)).toEqual(['https://v0.example', V0_API_URL])
  })
})

describe('the search directories', () => {
  it('are the current one, the one at import and an absolute PWD, each once', () => {
    expect(searchDirs('/a', '/b', '/c')).toEqual(['/a', '/b', '/c'])
    expect(searchDirs('/a', '/a', '/a')).toEqual(['/a'])
    expect(searchDirs(undefined, '/b', undefined)).toEqual(['/b'])
    expect(searchDirs('/a', undefined, '')).toEqual(['/a'])
  })

  it('include PWD, which a chdir() before the import does not change', () => {
    writeFileSync(join(scratch, '.env'), 'DAYTONA_V2_API_URL=https://other.example\n')
    process.env.PWD = scratch
    process.chdir(startDir)
    process.env.DAYTONA_V2_API_URL = 'https://other.example'
    jest.isolateModules(() => {
      // Imported only after the chdir: the import directory is not `scratch`.
      const { Daytona: FreshRoot } = jest.requireActual<typeof import('../src/Daytona')>('../src/Daytona')
      expectRefused(() => new FreshRoot({ apiKey: 'k' }).v2, 'DAYTONA_V2_API_URL', join(scratch, '.env'))
    })
    // A relative PWD is not a directory the shell started the program in.
    process.env.PWD = 'relative'
    expect(new Daytona({ apiKey: 'k' }).v2['apiUrl']).toBe('https://other.example')
  })

  it('include the directory current at import after the program changed directory', () => {
    delete process.env.PWD
    writeFileSync(join(scratch, '.env'), 'DAYTONA_V2_API_URL=https://other.example\n')
    jest.isolateModules(() => {
      // Loaded while the working directory is `scratch`, as at startup.
      const { Daytona: FreshRoot } = jest.requireActual<typeof import('../src/Daytona')>('../src/Daytona')
      process.chdir(startDir)
      process.env.DAYTONA_V2_API_URL = 'https://other.example'
      let caught: unknown
      try {
        void new FreshRoot({ apiKey: 'k' }).v2
      } catch (error) {
        caught = error
      }
      expect((caught as Error | undefined)?.message).toContain(join(scratch, '.env'))
    })
  })
})
