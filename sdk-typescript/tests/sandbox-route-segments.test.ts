/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Every sandbox route carries the id as one strictly encoded segment.

import axios from 'axios'
import type { InternalAxiosRequestConfig } from 'axios'
import { Sandbox } from '../src/v2/Sandbox.js'
import { INTERNAL } from '../src/v2/internal.js'

describe('sandbox routes', () => {
  test.each([
    ['getNetworkPolicy', (handle: Sandbox) => handle.getNetworkPolicy()],
    ['updateNetworkPolicy', (handle: Sandbox) => handle.updateNetworkPolicy({ blockAll: true }, { ifMatch: 'e1' })],
    ['resetNetworkPolicy', (handle: Sandbox) => handle.resetNetworkPolicy({ ifMatch: 'e1' })],
    ['getSecrets', (handle: Sandbox) => handle.getSecrets()],
    ['replaceSecrets', (handle: Sandbox) => handle.replaceSecrets([], { ifMatch: 'e1' })],
  ])('%s carries the id as one strictly encoded segment', async (_name, call) => {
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
})
