/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Every sandbox route carries the id as one strictly encoded segment.

import axios from 'axios'
import type { InternalAxiosRequestConfig } from 'axios'
import { Sandbox } from '../src/v2/Sandbox.js'
import { INTERNAL } from '../src/v2/internal.js'
import { BadRequestError } from '../src/v2/errors/DaytonaError.js'

const ROUTES: ReadonlyArray<readonly [string, (handle: Sandbox) => Promise<unknown>]> = [
  ['getNetworkPolicy', (handle) => handle.getNetworkPolicy()],
  ['updateNetworkPolicy', (handle) => handle.updateNetworkPolicy({ blockAll: true }, { ifMatch: 'e1' })],
  ['resetNetworkPolicy', (handle) => handle.resetNetworkPolicy({ ifMatch: 'e1' })],
  ['getSecrets', (handle) => handle.getSecrets()],
  ['replaceSecrets', (handle) => handle.replaceSecrets([], { ifMatch: 'e1' })],
]

describe('sandbox routes', () => {
  test.each(ROUTES)('%s carries the id as one strictly encoded segment', async (_name, call) => {
    // Given an id with the characters encodeURIComponent leaves bare.
    const urls: string[] = []
    const instance = axios.create({
      adapter: async (config: InternalAxiosRequestConfig) => {
        urls.push(config.url ?? '')
        throw new Error('stop after the request line')
      },
    })
    const handle = new Sandbox(INTERNAL, { sandbox: "a!b'(c)*d", api: instance })
    // When the route is called.
    await call(handle).catch(() => undefined)
    // Then the id is one segment, encoded as every other sandbox route encodes it.
    expect(urls).toHaveLength(1)
    expect(urls[0]).toMatch(/^\/sandboxes\/a%21b%27%28c%29%2Ad\/(network-policy|secrets)$/)
  })

  test.each(ROUTES.flatMap(([name, call]) => ['.', '..'].map((id) => [name, id, call] as const)))(
    '%s refuses the id %j before any request', async (_name, id, call) => {
      const urls: string[] = []
      const instance = axios.create({
        adapter: async (config: InternalAxiosRequestConfig) => {
          urls.push(config.url ?? '')
          throw new Error('unexpected request')
        },
      })
      const failure = await call(new Sandbox(INTERNAL, { sandbox: id, api: instance })).catch((error: unknown) => error)
      expect(failure).toBeInstanceOf(BadRequestError)
      expect(failure).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK', message: expect.stringMatching(/sandbox id/) })
      expect(urls).toEqual([])
    },
  )
})
