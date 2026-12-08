/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Daytona } from '../src/v2/Daytona'
import { BadRequestError, PreconditionFailedError, PreconditionRequiredError } from '../src/v2/index'
import { lazySandbox } from './lazySandbox'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'
import type { FakeApi, PlannedResponse } from './networkPolicyTestServer'
import type { CreateProcessExitActionOptions } from '../src/v2/index'

const PATH = '/sandboxes/sbx/process-exit-action'
const CREATED_AT = '2026-01-01T00:00:00Z'
let api: FakeApi | undefined
let client: Daytona | undefined
const previousUrl = process.env.DAYTONA_V2_API_URL

async function sandboxWith(...responses: PlannedResponse[]) {
  api = await startFakeApi(responses)
  process.env.DAYTONA_V2_API_URL = api.url
  client = new Daytona({ apiKey: 'key' })
  return { sandbox: lazySandbox(client, 'sbx'), api }
}

afterEach(async () => {
  if (previousUrl === undefined) delete process.env.DAYTONA_V2_API_URL
  else process.env.DAYTONA_V2_API_URL = previousUrl
  await client?.close()
  await api?.close()
  client = undefined
  api = undefined
})

it.each([undefined, 86_400])('arms and parses a process exit action with delay %s', async (delaySeconds) => {
  const { sandbox, api } = await sandboxWith({
    status: 201,
    headers: { ETag: '"action-1"' },
    body: {
      id: 'action-1', pid: 42, action: 'stop', delay_seconds: delaySeconds ?? 0,
      status: 'armed', created_at: CREATED_AT, future_field: true,
    },
  })
  const result = await sandbox.createProcessExitAction({ pid: 42, action: 'stop', delaySeconds })

  const request = sentRequest(api, 1)
  expect(request).toMatchObject({ method: 'POST', path: PATH, headers: { 'content-type': 'application/json' } })
  expect(jsonBody(request)).toEqual(
    delaySeconds === undefined ? { pid: 42, action: 'stop' } : { pid: 42, action: 'stop', delay_seconds: delaySeconds },
  )
  expect(result).toEqual({
    id: 'action-1', pid: 42, action: 'stop', rawAction: 'stop', delaySeconds: delaySeconds ?? 0,
    status: 'armed', rawStatus: 'armed', createdAt: CREATED_AT,
  })
  expect(Object.isFrozen(result)).toBe(true)
})

it.each([{}, { id: null, pid: null, action: null, delay_seconds: null, created_at: null }])(
  'reads an unset action without an ETag (%j)',
  async (fields) => {
    const { sandbox, api } = await sandboxWith({ status: 200, body: { status: 'unset', ...fields } })
    const result = await sandbox.getProcessExitAction()

    expect(sentRequest(api, 1)).toMatchObject({ method: 'GET', path: PATH, body: '' })
    expect(result).toEqual({ status: 'unset', rawStatus: 'unset' })
  },
)

it('preserves future status and action values', async () => {
  const { sandbox } = await sandboxWith({ status: 200, body: { status: 'future-status', action: 'future-action' } })
  await expect(sandbox.getProcessExitAction()).resolves.toEqual({
    status: 'unknown', rawStatus: 'future-status', action: 'unknown', rawAction: 'future-action',
  })
})

it.each([{}, { status: 12 }, { status: 'armed', pid: true }, { status: 'armed', created_at: '2026-01-01' },
  { status: 'armed', delay_seconds: -1 }])('rejects a malformed response (%j)', async (body) => {
  const { sandbox } = await sandboxWith({ status: 200, body })
  await expect(sandbox.getProcessExitAction()).rejects.toBeInstanceOf(BadRequestError)
})

it('cancels only the action named by the verbatim If-Match value', async () => {
  const { sandbox, api } = await sandboxWith({ status: 204, body: '' })
  await expect(sandbox.cancelProcessExitAction({ ifMatch: '"action-1"' })).resolves.toBeUndefined()
  expect(sentRequest(api, 1)).toMatchObject({
    method: 'DELETE', path: PATH, headers: { 'if-match': '"action-1"' }, body: '',
  })
})

it.each([
  [412, 'STALE_PROCESS_EXIT_ACTION', PreconditionFailedError],
  [428, 'IF_MATCH_REQUIRED', PreconditionRequiredError],
])('preserves the API precondition error %i %s', async (status, code, error) => {
  const { sandbox, api } = await sandboxWith({ status, body: { code, source: 'DAYTONA_API', message: 'refused' } })
  const result = sandbox.cancelProcessExitAction({ ifMatch: 'action-1' })
  await expect(result).rejects.toBeInstanceOf(error)
  await expect(result).rejects.toMatchObject({ code, source: 'DAYTONA_API' })
  expect(api.requests).toHaveLength(1)
})

it.each([{ pid: 2 ** 31 }, { action: 'restart' }, { delaySeconds: 0.5 }, { delaySeconds: 86_401 }, { extra: true }])(
  'rejects invalid create options before I/O (%j)',
  async (overrides) => {
    const { sandbox, api } = await sandboxWith()
    const options: CreateProcessExitActionOptions = JSON.parse(JSON.stringify({ pid: 42, action: 'stop', ...overrides }))
    await expect(sandbox.createProcessExitAction(options)).rejects.toBeInstanceOf(BadRequestError)
    expect(api.requests).toHaveLength(0)
  },
)
