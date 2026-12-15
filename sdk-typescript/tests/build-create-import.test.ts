/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { BadRequestError, ImageBuilder } from '../src/v2/index'
import { imageWire } from './artifactFixtures'
import { clientAt } from './helpers/client'

afterEach(() => { jest.restoreAllMocks(); jest.useRealTimers() })

it.each([ImageBuilder.fromDockerfile('FROM alpine'), ImageBuilder.fromRegistry('alpine')])('rejects a zero create timeout before submitting %p', async (builder) => {
  // Given either build source and a transport recording every request.
  const client = clientAt('https://api.example')
  const requests: string[] = []
  client.v2['api'].defaults.adapter = async (config) => {
    requests.push(`${config.method} ${config.url}`)
    return { data: { id: 'img-one' }, status: 200, statusText: 'OK', headers: {}, config }
  }
  try {
    // When an explicit zero create timeout is supplied.
    const error: unknown = await client.v2.createFromBuild(builder, { createTimeoutSeconds: 0 }).catch((error: unknown) => error)
    // Then the SDK refuses it without submitting a billed build or any request.
    expect(error).toBeInstanceOf(BadRequestError)
    expect(error).toMatchObject({ statusCode: 400, code: 'BAD_REQUEST', source: 'SDK' })
    expect(requests).toEqual([])
  } finally {
    await client.close()
  }
})

it.each([true, false])('keeps the full create timeout after a registry import exceeds it (pending hold: %s)', async (pendingHold) => {
  // Given an import that takes longer than the explicit sandbox create budget,
  // with no lastBuild duration to distinguish pulling from queueing.
  jest.useFakeTimers({ now: 0 })
  jest.spyOn(performance, 'now').mockImplementation(() => Date.now())
  const client = clientAt('https://api.example')
  let reads = 0
  let sandboxBody: unknown
  client.v2['api'].defaults.adapter = async (config) => {
    let data: unknown
    if (config.method === 'post' && config.url === '/images') {
      data = { id: 'img-one', status: 'pending' }
    } else if (config.method === 'get' && config.url === '/images/img-one') {
      reads += 1
      jest.setSystemTime((reads - 1) * 70_000)
      data = imageWire({ status: reads === 1 || (pendingHold && reads === 2) ? 'pending' : 'ready' })
    } else if (config.method === 'post' && config.url === '/sandboxes') {
      sandboxBody = JSON.parse(String(config.data))
      data = { id: 'sbx-one', status: 'running' }
    } else {
      throw new Error(`unexpected request ${config.method} ${config.url}`)
    }
    return { data, status: 200, statusText: 'OK', headers: { 'content-type': 'application/json' }, config }
  }
  try {
    // When a bare registry builder is passed through createFromBuild.
    await client.v2.createFromBuild(ImageBuilder.fromRegistry('alpine'), { createTimeoutSeconds: 60 })
    // Then import readiness is not capped by that budget or deducted from it.
    expect(sandboxBody).toMatchObject({ create_timeout_seconds: 60 })
  } finally {
    await client.close()
  }
})
