// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

// Credential precedence: a credential set in code or in the process environment wins over
// .env / .env.local. Every case writes real dotenv files, sends one request through the real
// transport to a local listener and checks the headers on the wire. The SDK reads the files
// only when the `dotenv` package resolves from its location, so each case runs both with
// `dotenv` resolvable and as a plain install where it is not.

import * as fs from 'fs'
import * as http from 'http'
import type { AddressInfo } from 'net'
import * as os from 'os'
import * as path from 'path'

import type { Daytona as DaytonaClass, DaytonaConfig } from '../Daytona'

const FILE_KEY = 'file-api-key'
const FILE_JWT = 'file-jwt'
const FILE_ORG = 'file-org'
const CALLER_KEY = 'caller-api-key'
const CALLER_JWT = 'caller-jwt'
const CALLER_ORG = 'caller-org'

type Wire = { authorization?: string; organizationId?: string }

type Listener = { url: string; requests: Wire[]; close: () => Promise<void> }

function startListener(): Promise<Listener> {
  const requests: Wire[] = []
  const server = http.createServer((req, res) => {
    req.resume()
    req.on('end', () => {
      const organizationId = req.headers['x-daytona-organization-id']
      requests.push({
        authorization: req.headers.authorization,
        organizationId: Array.isArray(organizationId) ? organizationId.join(',') : organizationId,
      })
      res.writeHead(200, { 'Content-Type': 'application/json' })
      res.end('[]')
    })
  })
  return new Promise((resolve) => {
    server.listen(0, '127.0.0.1', () => {
      const { port } = server.address() as AddressInfo
      resolve({
        url: `http://127.0.0.1:${port}`,
        requests,
        close: () => new Promise((done) => server.close(() => done())),
      })
    })
  })
}

type Install = 'dotenv resolvable' | 'plain install'

// The organization ID each client handed to its event stream, in construction order.
const eventStreamOrganizationIds: (string | undefined)[] = []

/** Loads the SDK in its own module registry, with or without a resolvable `dotenv`. */
function loadDaytona(install: Install): typeof DaytonaClass {
  let loaded: typeof DaytonaClass | undefined
  jest.isolateModules(() => {
    if (install === 'plain install') {
      jest.doMock('dotenv', () => {
        throw new Error("Cannot find module 'dotenv'")
      })
    }
    jest.doMock('../utils/EventDispatcher', () => {
      const actual = jest.requireActual('../utils/EventDispatcher') as typeof import('../utils/EventDispatcher')
      class RecordingEventDispatcher extends actual.EventDispatcher {
        constructor(...args: ConstructorParameters<typeof actual.EventDispatcher>) {
          super(...args)
          eventStreamOrganizationIds.push(args[2])
        }
      }
      return { ...actual, EventDispatcher: RecordingEventDispatcher }
    })
    loaded = (require('../Daytona') as typeof import('../Daytona')).Daytona
  })
  if (!loaded) throw new Error('the SDK did not load')
  return loaded
}

function writeDotenv(dir: string, name: '.env' | '.env.local', values: Record<string, string>): void {
  const text = Object.entries(values)
    .map(([key, value]) => `DAYTONA_${key}=${value}\n`)
    .join('')
  fs.writeFileSync(path.join(dir, name), text)
}

describe.each<Install>(['dotenv resolvable', 'plain install'])('credential precedence (%s)', (install) => {
  const readsFiles = install === 'dotenv resolvable'
  const savedEnv = { ...process.env }
  const originalCwd = process.cwd()
  let Daytona: typeof DaytonaClass
  let listener: Listener
  let workdir: string

  beforeAll(() => {
    Daytona = loadDaytona(install)
  })

  beforeEach(async () => {
    for (const key of Object.keys(process.env)) {
      if (key.startsWith('DAYTONA_')) delete process.env[key]
    }
    listener = await startListener()
    eventStreamOrganizationIds.length = 0
    process.env.DAYTONA_API_URL = listener.url
    workdir = fs.mkdtempSync(path.join(os.tmpdir(), 'daytona-credentials-'))
    process.chdir(workdir)
  })

  afterEach(async () => {
    process.chdir(originalCwd)
    fs.rmSync(workdir, { recursive: true, force: true })
    await listener.close()
    process.env = { ...savedEnv }
  })

  const send = async (config?: DaytonaConfig): Promise<Wire> => {
    const daytona = new Daytona(config)
    try {
      await daytona.volume.list()
    } finally {
      await daytona[Symbol.asyncDispose]()
    }
    expect(listener.requests).toHaveLength(1)
    return listener.requests[0]
  }

  it.each(['.env', '.env.local'] as const)(
    'uses a key from %s only when the caller supplies no credential',
    async (dotenv) => {
      writeDotenv(workdir, dotenv, { API_KEY: FILE_KEY })

      if (readsFiles) {
        expect(await send()).toEqual({ authorization: `Bearer ${FILE_KEY}` })
      } else {
        expect(() => new Daytona()).toThrow('Authentication credentials not found.')
      }
    },
  )

  it('uses a JWT and organization ID from the files together when the caller supplies no credential', async () => {
    writeDotenv(workdir, '.env', { JWT_TOKEN: FILE_JWT, ORGANIZATION_ID: FILE_ORG })

    if (readsFiles) {
      expect(await send()).toEqual({ authorization: `Bearer ${FILE_JWT}`, organizationId: FILE_ORG })
    } else {
      expect(() => new Daytona()).toThrow('Authentication credentials not found.')
    }
  })

  it.each(['.env', '.env.local'] as const)('lets a process-env JWT win over a key in %s', async (dotenv) => {
    writeDotenv(workdir, dotenv, { API_KEY: FILE_KEY })
    process.env.DAYTONA_JWT_TOKEN = CALLER_JWT
    process.env.DAYTONA_ORGANIZATION_ID = CALLER_ORG

    expect(await send()).toEqual({ authorization: `Bearer ${CALLER_JWT}`, organizationId: CALLER_ORG })
  })

  it('lets a constructor JWT win over a file key', async () => {
    writeDotenv(workdir, '.env', { API_KEY: FILE_KEY })

    expect(await send({ jwtToken: CALLER_JWT, organizationId: CALLER_ORG })).toEqual({
      authorization: `Bearer ${CALLER_JWT}`,
      organizationId: CALLER_ORG,
    })
  })

  it('lets a process-env key win over a file key', async () => {
    writeDotenv(workdir, '.env', { API_KEY: FILE_KEY })
    process.env.DAYTONA_API_KEY = CALLER_KEY

    expect(await send()).toEqual({ authorization: `Bearer ${CALLER_KEY}` })
  })

  it.each(['process env', 'constructor'] as const)(
    'does not combine a caller key from the %s with a JWT or organization ID from the files',
    async (keySource) => {
      writeDotenv(workdir, '.env', { JWT_TOKEN: FILE_JWT, ORGANIZATION_ID: FILE_ORG })
      let config: DaytonaConfig | undefined
      if (keySource === 'process env') {
        process.env.DAYTONA_API_KEY = CALLER_KEY
      } else {
        config = { apiKey: CALLER_KEY }
      }

      expect(await send(config)).toEqual({ authorization: `Bearer ${CALLER_KEY}` })
      // The organization ID also feeds the event stream; a file's value must not reach it.
      expect(eventStreamOrganizationIds).toEqual([undefined])
    },
  )

  it('lets a constructor JWT win over a process-env key', async () => {
    process.env.DAYTONA_API_KEY = CALLER_KEY

    expect(await send({ jwtToken: CALLER_JWT, organizationId: CALLER_ORG })).toEqual({
      authorization: `Bearer ${CALLER_JWT}`,
      organizationId: CALLER_ORG,
    })
  })

  it("does not take a caller JWT's organization ID from the files", async () => {
    writeDotenv(workdir, '.env', { API_KEY: FILE_KEY, ORGANIZATION_ID: FILE_ORG })
    process.env.DAYTONA_JWT_TOKEN = CALLER_JWT

    expect(() => new Daytona()).toThrow('DAYTONA_ORGANIZATION_ID is required')
    expect(listener.requests).toHaveLength(0)
  })

  it('takes a constructor JWT organization ID from the process environment', async () => {
    writeDotenv(workdir, '.env', { ORGANIZATION_ID: FILE_ORG })
    process.env.DAYTONA_ORGANIZATION_ID = CALLER_ORG

    expect(await send({ jwtToken: CALLER_JWT })).toEqual({
      authorization: `Bearer ${CALLER_JWT}`,
      organizationId: CALLER_ORG,
    })
  })

  describe('empty credential values count as unset', () => {
    it.each(['DAYTONA_API_KEY', 'DAYTONA_JWT_TOKEN'])(
      'an empty process-env %s does not block a file key',
      async (name) => {
        writeDotenv(workdir, '.env', { API_KEY: FILE_KEY })
        process.env[name] = ''

        if (readsFiles) {
          expect(await send()).toEqual({ authorization: `Bearer ${FILE_KEY}` })
        } else {
          expect(() => new Daytona()).toThrow('Authentication credentials not found.')
        }
      },
    )

    it('an empty process-env JWT does not block a file JWT', async () => {
      writeDotenv(workdir, '.env', { JWT_TOKEN: FILE_JWT, ORGANIZATION_ID: FILE_ORG })
      process.env.DAYTONA_JWT_TOKEN = ''

      if (readsFiles) {
        expect(await send()).toEqual({ authorization: `Bearer ${FILE_JWT}`, organizationId: FILE_ORG })
      } else {
        expect(() => new Daytona()).toThrow('Authentication credentials not found.')
      }
    })

    it('an empty constructor key does not block a file key', async () => {
      writeDotenv(workdir, '.env', { API_KEY: FILE_KEY })

      if (readsFiles) {
        expect(await send({ apiKey: '' })).toEqual({ authorization: `Bearer ${FILE_KEY}` })
      } else {
        expect(() => new Daytona({ apiKey: '' })).toThrow('Authentication credentials not found.')
      }
    })

    it('an empty process-env organization ID does not block the file organization ID', async () => {
      writeDotenv(workdir, '.env', { JWT_TOKEN: FILE_JWT, ORGANIZATION_ID: FILE_ORG })
      process.env.DAYTONA_ORGANIZATION_ID = ''

      if (readsFiles) {
        expect(await send()).toEqual({ authorization: `Bearer ${FILE_JWT}`, organizationId: FILE_ORG })
      } else {
        expect(() => new Daytona()).toThrow('Authentication credentials not found.')
      }
    })

    it('an empty key in .env.local does not hide the key in .env', async () => {
      writeDotenv(workdir, '.env', { API_KEY: FILE_KEY })
      writeDotenv(workdir, '.env.local', { API_KEY: '' })

      if (readsFiles) {
        expect(await send()).toEqual({ authorization: `Bearer ${FILE_KEY}` })
      } else {
        expect(() => new Daytona()).toThrow('Authentication credentials not found.')
      }
    })

    it('an empty JWT in .env.local does not hide the JWT in .env', async () => {
      writeDotenv(workdir, '.env', { JWT_TOKEN: FILE_JWT, ORGANIZATION_ID: FILE_ORG })
      writeDotenv(workdir, '.env.local', { JWT_TOKEN: '', ORGANIZATION_ID: '' })

      if (readsFiles) {
        expect(await send()).toEqual({ authorization: `Bearer ${FILE_JWT}`, organizationId: FILE_ORG })
      } else {
        expect(() => new Daytona()).toThrow('Authentication credentials not found.')
      }
    })
  })
})
