/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { AxiosError } from 'axios'
import type { InternalAxiosRequestConfig } from 'axios'
import { ImageBuilder, ImageBuildTimeoutError } from '../src/v2/index'
import type { CreateFromBuildOptions } from '../src/v2/types'
import { imageWire } from './artifactFixtures'
import { clientAt } from './helpers/client'

interface Observation {
  readonly seconds: number
  readonly status: string
  readonly duration?: number
  readonly responseStatus?: number
}

function buildApi(observations: readonly Observation[], submissionSeconds = 0) {
  jest.useFakeTimers({ now: 0 })
  const client = clientAt('https://api.example')
  const requests: InternalAxiosRequestConfig[] = []
  let read = 0
  jest.spyOn(performance, 'now').mockImplementation(() => Date.now())
  client.v2['api'].defaults.adapter = async (config) => {
    requests.push(config)
    let data: unknown
    if (config.method === 'post' && config.url === '/images') {
      jest.setSystemTime(Date.now() + submissionSeconds * 1000)
      data = { id: 'img-one', status: 'pending' }
    } else if (config.method === 'get' && config.url === '/images/img-one') {
      const observation = observations[read++]
      if (observation === undefined) throw new Error('unexpected image read')
      jest.setSystemTime((submissionSeconds + observation.seconds) * 1000)
      if (observation.responseStatus !== undefined) {
        const status = observation.responseStatus
        const response = {
          config, status, statusText: String(status), headers: { 'content-type': 'application/json' },
          data: { code: status === 408 ? 'REQUEST_TIMEOUT' : 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API', message: 'busy' },
        }
        throw new AxiosError('Request failed', AxiosError.ERR_BAD_RESPONSE, config, undefined, response)
      }
      data = imageWire({
        status: observation.status,
        ...(observation.duration === undefined ? {} : {
          last_build: {
            id: 'build-one', image_id: 'img-one', status: 'succeeded',
            cpu: 1, memory_mib: 1024, region_id: 'region-a',
            started_at: '2026-01-01T00:00:00Z', ended_at: '2026-01-01T00:05:00Z',
            duration_seconds: observation.duration, charge_status: 'charged',
            created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:05:00Z',
          },
        }),
      })
    } else if (config.method === 'post' && config.url === '/sandboxes') {
      data = { id: 'sbx-one', status: 'running' }
    } else {
      throw new Error(`unexpected request ${config.method} ${config.url}`)
    }
    return { data, status: 200, statusText: 'OK', headers: { 'content-type': 'application/json' }, config }
  }
  return {
    client,
    requests,
    create: (options: CreateFromBuildOptions) => client.v2.createFromBuild(ImageBuilder.fromDockerfile('FROM alpine'), options),
    sandboxBody: (): unknown => {
      const request = requests.find((request) => request.url === '/sandboxes')
      return request === undefined ? undefined : JSON.parse(String(request.data))
    },
  }
}

afterEach(() => { jest.restoreAllMocks(); jest.useRealTimers() })

it.each([0, 1000])('subtracts only builder queue time and excludes %s seconds of submission', async (submissionSeconds) => {
  // Given a 100-second queue followed by a 300-second build.
  const api = buildApi([
    { seconds: 0, status: 'pending' },
    { seconds: 100, status: 'building' },
    { seconds: 400, status: 'ready', duration: 300 },
  ], submissionSeconds)
  try {
    // When the explicit create budget is 600 seconds.
    await api.create({ createTimeoutSeconds: 600, waitSeconds: 9 })
    // Then sandbox capacity gets the unused 500 seconds, and its full wait.
    expect(api.sandboxBody()).toMatchObject({ create_timeout_seconds: 500, wait_seconds: 9 })
  } finally {
    await api.client.close()
  }
})

it('caps pending holds at the create deadline and refuses a pending build at equality', async () => {
  // Given a pending response at exactly the 60-second budget.
  const api = buildApi([
    { seconds: 0, status: 'pending' },
    { seconds: 59.5, status: 'pending' },
    { seconds: 60, status: 'pending' },
    { seconds: 61, status: 'ready', duration: 60 },
  ])
  try {
    // When the builder never starts within the create budget.
    const error: unknown = await api.create({ createTimeoutSeconds: 60 }).catch((error: unknown) => error)
    // Then no sandbox is submitted, and the image remains identifiable.
    expect(error).toBeInstanceOf(ImageBuildTimeoutError)
    expect(error).toMatchObject({
      statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', imageId: 'img-one',
      message: 'image build did not start within createTimeoutSeconds (60 s); no sandbox was created',
    })
    expect(api.sandboxBody()).toBeUndefined()
    const holds = api.requests.filter((request) => request.params?.wait === 'ready')
    expect(holds.map((request) => request.params.timeout_ms)).toEqual([60_000, 500])
    expect(holds.map((request) => request.timeout)).toEqual([60_000, 500])
  } finally {
    await api.client.close()
  }
})

it.each([
  { seconds: 400, duration: 300, budget: 100 },
  { seconds: 400.5, duration: 300, budget: 101 },
])('refuses sandbox creation when the ready image leaves less than a whole second: %j', async ({ seconds, duration, budget }) => {
  // Given an image whose completed build consumed all available queue budget.
  const api = buildApi([{ seconds: 0, status: 'building' }, { seconds, status: 'ready', duration }])
  try {
    // When the image becomes ready.
    const error: unknown = await api.create({ createTimeoutSeconds: budget }).catch((error: unknown) => error)
    // Then the timeout is local and no sandbox is created.
    expect(error).toBeInstanceOf(ImageBuildTimeoutError)
    expect(error).toMatchObject({
      statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK', imageId: 'img-one',
      message: `createTimeoutSeconds (${budget} s) ran out while the image build waited to start; no sandbox was created`,
    })
    expect(api.sandboxBody()).toBeUndefined()
  } finally {
    await api.client.close()
  }
})

it.each([undefined, null, -1])('preserves sandbox-only semantics for createTimeoutSeconds=%s', async (budget) => {
  // Given queueing longer than the sandbox's eventual budget.
  const api = buildApi([{ seconds: 0, status: 'pending' }, { seconds: 1000, status: 'ready', duration: 300 }])
  const options: CreateFromBuildOptions = {}
  // Include the plain-JavaScript null case without widening the public type.
  if (budget !== undefined) Object.defineProperty(options, 'createTimeoutSeconds', { value: budget, enumerable: true })
  try {
    // When no explicit positive create budget was supplied.
    await api.create(options)
    // Then omitted/null stay omitted and -1 is forwarded unchanged.
    const body = api.sandboxBody()
    expect(body).toBeDefined()
    if (budget === -1) expect(body).toMatchObject({ create_timeout_seconds: -1 })
    else expect(body).not.toHaveProperty('create_timeout_seconds')
  } finally {
    await api.client.close()
  }
})

it.each(['building', 'pending'])('keeps the pending deadline lifted after unknown build_queued even when %s follows', async (status) => {
  // Given an unknown state followed by a possibly lagging pending observation.
  const api = buildApi([
    { seconds: 0, status: 'pending' },
    { seconds: 10, status: 'build_queued' },
    { seconds: 70, status },
    { seconds: 100, status: 'building' },
    { seconds: 310, status: 'ready', duration: 300 },
  ])
  try {
    // When only pending is budgeted.
    await api.create({ createTimeoutSeconds: 60 })
    // Then the build runs to readiness, leaving 50 seconds for sandbox capacity.
    expect(api.sandboxBody()).toMatchObject({ create_timeout_seconds: 50 })
  } finally {
    await api.client.close()
  }
})

it.each([
  { seconds: 100, duration: undefined, expected: 500 },
  { seconds: 400.25, duration: 300, expected: 499 },
  { seconds: 100, duration: 300, expected: 600 },
])('floors remaining seconds and clamps queue time using lastBuild: %j', async ({ seconds, duration, expected }) => {
  // Given either missing duration, fractional queue time, or duration beyond elapsed time.
  const api = buildApi([{ seconds: 0, status: 'building' }, { seconds, status: 'ready', duration }])
  try {
    // When the ready image is converted to a sandbox create.
    await api.create({ createTimeoutSeconds: 600 })
    // Then only non-negative queue time is deducted, in whole wire seconds.
    expect(api.sandboxBody()).toMatchObject({ create_timeout_seconds: expected })
  } finally {
    await api.client.close()
  }
})

it('preserves the earlier build deadline and its existing timeout message', async () => {
  // Given a 30-second build deadline before a 60-second queue deadline.
  const api = buildApi([
    { seconds: 0, status: 'pending' },
    { seconds: 30, status: 'pending' },
    { seconds: 31, status: 'ready', duration: 30 },
  ])
  try {
    // When the build deadline elapses while pending.
    const error: unknown = await api.create({ createTimeoutSeconds: 60, buildTimeoutSeconds: 30 }).catch((error: unknown) => error)
    // Then the build timeout wins, rather than relabeling it as a queue timeout.
    expect(error).toMatchObject({
      constructor: ImageBuildTimeoutError, statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK',
      imageId: 'img-one', message: 'image build did not finish before timeout',
    })
    expect(api.sandboxBody()).toBeUndefined()
    expect(api.requests.find((request) => request.params?.wait === 'ready')?.params.timeout_ms).toBe(30_000)
  } finally {
    await api.client.close()
  }
})

it.each([
  { createTimeoutSeconds: 60, buildTimeoutSeconds: 30, message: 'image build did not finish before timeout' },
  { createTimeoutSeconds: 30, buildTimeoutSeconds: 60, message: 'image build did not start within createTimeoutSeconds (30 s); no sandbox was created' },
])('keeps the transient read failure under the earlier timeout: %j', async ({ message, ...options }) => {
  // Given a transient read failure at the earlier of the two deadlines.
  const api = buildApi([
    { seconds: 0, status: 'pending' },
    { seconds: 30, status: 'pending', responseStatus: 503 },
  ])
  try {
    // When the read cannot be retried within that budget.
    const error: unknown = await api.create(options).catch((error: unknown) => error)
    // Then timeout provenance survives both the artifact wait and image-build wrapper.
    expect(error).toMatchObject({
      constructor: ImageBuildTimeoutError, statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'SDK',
      imageId: 'img-one', message, cause: { cause: { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' } },
    })
    expect(api.sandboxBody()).toBeUndefined()
  } finally {
    await api.client.close()
  }
})

it('keeps a server 408 under an explicit create budget unchanged', async () => {
  // Given a server timeout while both local budgets still have time left.
  const api = buildApi([
    { seconds: 0, status: 'pending' },
    { seconds: 1, status: 'pending', responseStatus: 408 },
  ])
  try {
    // When the server refuses the observation read.
    const error: unknown = await api.create({ createTimeoutSeconds: 60, buildTimeoutSeconds: 30 }).catch((error: unknown) => error)
    // Then it remains a server timeout, not an image-build queue timeout.
    expect(error).not.toBeInstanceOf(ImageBuildTimeoutError)
    expect(error).toMatchObject({ statusCode: 408, code: 'REQUEST_TIMEOUT', source: 'DAYTONA_API', message: 'busy' })
    expect(api.sandboxBody()).toBeUndefined()
  } finally {
    await api.client.close()
  }
})

it.each([
  { createTimeoutSeconds: 60, buildTimeoutSeconds: 30 },
  { createTimeoutSeconds: 30, buildTimeoutSeconds: 60 },
])('keeps a transient failure across successful pending observations: %j', async (options) => {
  // Given a transient failure followed by a successful pending hold before expiry.
  const api = buildApi([
    { seconds: 0, status: 'pending' }, { seconds: 1, status: 'pending', responseStatus: 503 },
    { seconds: 10, status: 'pending' }, { seconds: 30, status: 'pending' },
  ])
  try {
    // When a later pending round spends the queue or build budget.
    const outcome = api.create(options).catch((error: unknown) => error)
    await jest.runAllTimersAsync()
    // Then the timeout still carries the earlier transient failure.
    expect(await outcome).toMatchObject({
      constructor: ImageBuildTimeoutError, source: 'SDK', code: 'REQUEST_TIMEOUT', imageId: 'img-one',
      cause: { statusCode: 503, code: 'SERVICE_UNAVAILABLE', source: 'DAYTONA_API' },
    })
    expect(api.sandboxBody()).toBeUndefined()
  } finally { await api.client.close() }
})

it('cancels an internal observation retry pause when the client closes', async () => {
  // Given a transient readiness failure with both budgets still available.
  const api = buildApi([{ seconds: 0, status: 'pending' }, { seconds: 1, status: 'pending', responseStatus: 503 }])
  try {
    // When the client closes during the retry pause.
    const outcome = api.create({ createTimeoutSeconds: 60, buildTimeoutSeconds: 60 }).catch((error: unknown) => error)
    await jest.advanceTimersByTimeAsync(0)
    await api.client.close()
    // Then the pause ends with client closure, without creating a sandbox.
    expect(await outcome).toMatchObject({ code: 'CLIENT_CLOSED', source: 'SDK' })
    expect(api.sandboxBody()).toBeUndefined()
  } finally { await api.client.close() }
})
