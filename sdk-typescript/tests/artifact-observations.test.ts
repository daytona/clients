/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { getArtifact } from '../src/v2/artifactOptions'
import { ImagesService } from '../src/v2/Images'
import { INTERNAL } from '../src/v2/internal'
import { ReadRetry } from '../src/v2/readRetry'
import { artifactApi, imageWire } from './artifactFixtures'

beforeEach(() => { jest.useFakeTimers({ now: 0 }) })
afterEach(() => { jest.useRealTimers() })

it('waits for settlement when only retry state is shared', async () => {
  // Given a pending image and retry state shared with an enclosing wait.
  const { http, requests } = artifactApi(imageWire({ status: 'pending' }))
  const retry = new ReadRetry()
  // When the positive readiness budget expires without settlement.
  const outcome = getArtifact(http, '/images/img-one', { wait: 'ready', timeoutSeconds: 1.5 },
    () => ({ status: 'pending' }), retry).catch((error: unknown) => error)
  await jest.advanceTimersByTimeAsync(1500)
  // Then sharing retry state does not allow an intermediate return.
  expect(await outcome).toMatchObject({ code: 'REQUEST_TIMEOUT', source: 'SDK' })
  expect(requests).toHaveLength(2)
})

it('returns an intermediate observation to the create-flow observer', async () => {
  // Given a build that just left the builder queue.
  const { http, requests } = artifactApi(imageWire({ status: 'building' }))
  const observer = new ImagesService(INTERNAL, http).createBuildObserver()
  // When create observes the image under its own queue and build budgets.
  const image = await observer.get('img-one', 60)
  // Then the observer returns the building state after one read, without waiting for readiness.
  expect(image.status).toBe('building')
  expect(requests).toHaveLength(1)
})

it('returns an unsettled observation in explicit mode without shared retry state', async () => {
  // Given a pending image and no enclosing retry state.
  const { http, requests } = artifactApi(imageWire({ status: 'pending' }))
  // When single-observation mode is explicitly selected.
  const image = await getArtifact(http, '/images/img-one', { wait: 'ready', timeoutSeconds: 60 },
    () => ({ status: 'pending' }), undefined, true)
  // Then one successful hold is enough, independently of retry sharing.
  expect(image.status).toBe('pending')
  expect(requests).toHaveLength(1)
})
