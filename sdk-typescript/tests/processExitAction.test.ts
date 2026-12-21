/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { AxiosInstance } from 'axios'
import { Daytona } from '../src/v2/Daytona'
import { BadRequestError, ConflictError, NotFoundError, NotSupportedForClassError, PreconditionFailedError, codes } from '../src/v2/index'
import { cancelProcessExitAction, createProcessExitAction, getProcessExitAction } from '../src/v2/ProcessExitAction'
import type { CreateProcessExitActionOptions, ProcessExitAction } from '../src/v2/ProcessExitAction'
import type { Sandbox } from '../src/v2/Sandbox'
import { lazySandbox } from './lazySandbox'
import type { PlannedResponse } from './networkPolicyTestServer'
import { jsonBody, sentRequest, startFakeApi } from './networkPolicyTestServer'

const ARM_ID = '0123456789abcdef0123456789abcdef'
const ARMED = {
  id: ARM_ID,
  pid: 4242,
  action: 'delete',
  delay_seconds: 30,
  status: 'armed',
  created_at: '2026-12-18T08:00:00Z',
}
// The internal calls take the sandbox's API transport (a private field) and id.
function handle(sandbox: Sandbox): [AxiosInstance | undefined, string] {
  return [sandbox['api'], sandbox.id]
}

const UNSET = { id: null, pid: null, action: null, delay_seconds: null, status: 'unset', created_at: null }

async function withSandbox<T>(responses: PlannedResponse[], run: (sandbox: ReturnType<typeof lazySandbox>) => Promise<T>) {
  const api = await startFakeApi(responses)
  const previous = process.env.DAYTONA_V2_API_URL
  process.env.DAYTONA_V2_API_URL = api.url
  const client = new Daytona({ apiKey: 'key' })
  if (previous === undefined) delete process.env.DAYTONA_V2_API_URL
  else process.env.DAYTONA_V2_API_URL = previous
  try {
    return { api, result: await run(lazySandbox(client, 'sbx')) }
  } finally {
    await client.close()
    await api.close()
  }
}

describe('sandbox process exit action', () => {
  it('posts the process and action and returns the armed action', async () => {
    const { api, result } = await withSandbox(
      [{ status: 201, headers: { ETag: `"${ARM_ID}"` }, body: ARMED }],
      (sandbox) => createProcessExitAction(...handle(sandbox), { pid: 4242, action: 'delete', delaySeconds: 30 }),
    )
    const request = sentRequest(api, 1)
    expect([request.method, request.path]).toEqual(['POST', '/sandboxes/sbx/process-exit-action'])
    expect(jsonBody(request)).toEqual({ pid: 4242, action: 'delete', delay_seconds: 30 })
    const expected: ProcessExitAction = {
      status: 'armed',
      rawStatus: 'armed',
      id: ARM_ID,
      pid: 4242,
      action: 'delete',
      rawAction: 'delete',
      delaySeconds: 30,
      createdAt: '2026-12-18T08:00:00Z',
    }
    expect(result).toEqual(expected)
    expect(Object.isFrozen(result)).toBe(true)
  })

  it('sends a zero delay when none is given', async () => {
    const { api } = await withSandbox([{ status: 201, body: { ...ARMED, action: 'stop', delay_seconds: 0 } }], (sandbox) =>
      createProcessExitAction(...handle(sandbox), { pid: 7, action: 'stop' }),
    )
    expect(jsonBody(sentRequest(api, 1))).toEqual({ pid: 7, action: 'stop', delay_seconds: 0 })
  })

  it('reads an unset action with every other field absent', async () => {
    const { api, result } = await withSandbox([{ status: 200, body: UNSET }], (sandbox) => getProcessExitAction(...handle(sandbox)))
    const request = sentRequest(api, 1)
    expect([request.method, request.path]).toEqual(['GET', '/sandboxes/sbx/process-exit-action'])
    expect(result).toEqual({ status: 'unset', rawStatus: 'unset' })
    expect(Object.keys(result)).toEqual(['status', 'rawStatus'])
  })

  it('keeps values this release does not know on the raw fields', async () => {
    const { result } = await withSandbox(
      [{ status: 200, body: { ...ARMED, action: 'hibernate', status: 'cooling', created_at: null } }],
      (sandbox) => getProcessExitAction(...handle(sandbox)),
    )
    expect(result).toMatchObject({ action: 'unknown', rawAction: 'hibernate', status: 'unknown', rawStatus: 'cooling' })
    expect(result.createdAt).toBeUndefined()
  })

  it.each([
    [{ ...ARMED, status: null }, 'status'],
    [{ ...ARMED, status: undefined }, 'status'],
    [{ ...ARMED, pid: '4242' }, 'pid'],
    [{ ...ARMED, pid: 2 ** 31 }, 'pid'],
    [{ ...ARMED, delay_seconds: -1 }, 'delay_seconds'],
    [{ ...ARMED, created_at: 'yesterday' }, 'created_at'],
    [{ ...UNSET, id: ARM_ID }, 'id'],
    [{ ...UNSET, pid: 7 }, 'pid'],
    [{ ...UNSET, action: 'delete' }, 'action'],
  ])('refuses a response that breaks the contract (%j)', async (body, field) => {
    const failure = withSandbox([{ status: 200, body }], (sandbox) => getProcessExitAction(...handle(sandbox)))
    await expect(failure).rejects.toBeInstanceOf(BadRequestError)
    await expect(failure).rejects.toMatchObject({ source: 'SDK', message: expect.stringContaining(field) })
  })

  it('cancels with the action id as If-Match', async () => {
    const { api, result } = await withSandbox([{ status: 204, body: '' }], (sandbox) =>
      cancelProcessExitAction(...handle(sandbox), { ifMatch: ARM_ID }),
    )
    const request = sentRequest(api, 1)
    expect(result).toBeUndefined()
    expect([request.method, request.path]).toEqual(['DELETE', '/sandboxes/sbx/process-exit-action'])
    expect(request.headers['if-match']).toBe(ARM_ID)
  })

  it.each([
    [412, 'STALE_PROCESS_EXIT_ACTION', PreconditionFailedError],
    [404, 'NOT_FOUND', NotFoundError],
    [409, 'CONFLICT', ConflictError],
    [409, 'NOT_SUPPORTED_FOR_CLASS', NotSupportedForClassError],
  ] as const)('raises the typed error of a %d %s cancel refusal', async (status, code, errorClass) => {
    const failure = withSandbox([{ status, body: { code, message: 'refused', source: 'DAYTONA_API' } }], (sandbox) =>
      cancelProcessExitAction(...handle(sandbox), { ifMatch: ARM_ID }),
    )
    await expect(failure).rejects.toBeInstanceOf(errorClass)
    await expect(failure).rejects.toMatchObject({ code })
  })

  it('knows STALE_PROCESS_EXIT_ACTION in the code catalog', () => {
    expect(codes.API_ERROR_CODES).toContain('STALE_PROCESS_EXIT_ACTION')
    expect(codes.CODE_STATUS.STALE_PROCESS_EXIT_ACTION).toBe(412)
  })

  it.each([
    [{ pid: 0, action: 'delete' }, 'pid'],
    [{ pid: -1, action: 'delete' }, 'pid'],
    [{ pid: 2 ** 31, action: 'delete' }, 'pid'],
    [{ pid: 1.5, action: 'delete' }, 'pid'],
    [{ pid: '1', action: 'delete' }, 'pid'],
    [{ pid: 1, action: 'restart' }, 'action'],
    [{ pid: 1, action: 'DELETE' }, 'action'],
    [{ pid: 1, action: 'delete', delaySeconds: -1 }, 'delaySeconds'],
    [{ pid: 1, action: 'delete', delaySeconds: 86_401 }, 'delaySeconds'],
    [{ pid: 1, action: 'delete', delaySeconds: 1.5 }, 'delaySeconds'],
    [{ pid: 1, action: 'delete', delaySeconds: null }, 'delaySeconds'],
    [{ pid: 1, action: 'delete', delay: 5 }, 'delay'],
    [null, 'CreateProcessExitActionOptions'],
  ])('refuses %j before any request', async (options, message) => {
    const { api } = await withSandbox([], async (sandbox) => {
      const failure = createProcessExitAction(...handle(sandbox), options as unknown as CreateProcessExitActionOptions)
      await expect(failure).rejects.toBeInstanceOf(BadRequestError)
      await expect(failure).rejects.toMatchObject({ source: 'SDK', message: expect.stringContaining(message) })
    })
    expect(api.requests).toHaveLength(0)
  })

  it('without ifMatch, reads the armed action and cancels it', async () => {
    const { api } = await withSandbox([{ status: 200, body: ARMED }, { status: 204, body: '' }], (sandbox) =>
      cancelProcessExitAction(...handle(sandbox)),
    )
    expect(api.requests.map((r) => [r.method, r.path])).toEqual([
      ['GET', '/sandboxes/sbx/process-exit-action'],
      ['DELETE', '/sandboxes/sbx/process-exit-action'],
    ])
    expect(sentRequest(api, 2, 1).headers['if-match']).toBe(ARM_ID)
  })

  it('reads ifMatch null as omitted, as Python reads None', async () => {
    const { api } = await withSandbox([{ status: 200, body: ARMED }, { status: 204, body: '' }], (sandbox) =>
      cancelProcessExitAction(...handle(sandbox), { ifMatch: null }),
    )
    expect(api.requests.map((r) => r.method)).toEqual(['GET', 'DELETE'])
    expect(sentRequest(api, 2, 1).headers['if-match']).toBe(ARM_ID)
  })

  it.each([[''], [' padded'], ['id\r\nX-Injected: 1'], [null]])(
    'without ifMatch, refuses a read id %j that is no header value before the cancel',
    async (id) => {
      const { api } = await withSandbox([{ status: 200, body: { ...ARMED, id } }], async (sandbox) => {
        const failure = cancelProcessExitAction(...handle(sandbox))
        await expect(failure).rejects.toBeInstanceOf(BadRequestError)
        await expect(failure).rejects.toMatchObject({ source: 'SDK', message: expect.stringContaining('cannot be sent as If-Match') })
      })
      expect(api.requests.map((r) => r.method)).toEqual(['GET'])
    },
  )

  it('without ifMatch and nothing armed, throws NotFoundError and sends no cancel', async () => {
    const { api } = await withSandbox([{ status: 200, body: UNSET }], async (sandbox) => {
      const failure = cancelProcessExitAction(...handle(sandbox), {})
      await expect(failure).rejects.toBeInstanceOf(NotFoundError)
      await expect(failure).rejects.toMatchObject({ source: 'SDK' })
    })
    expect(api.requests.map((r) => r.method)).toEqual(['GET'])
  })

  it('names the action id when ifMatch is missing', async () => {
    await withSandbox([], async (sandbox) => {
      await expect(cancelProcessExitAction(...handle(sandbox), { ifMatch: '' })).rejects.toMatchObject({
        message: 'ifMatch must be a non-empty string (the id of the process exit action)',
      })
    })
  })

  it.each([[{ ifMatch: '' }], [{ ifMatch: ' id' }], [{ ifMatch: 'id\r\nX-Injected: 1' }], [{ ifMatch: ARM_ID, etag: 'x' }], [null]])(
    'refuses cancel options %j before any request',
    async (options) => {
      const { api } = await withSandbox([], async (sandbox) => {
        await expect(cancelProcessExitAction(...handle(sandbox), options as unknown as { ifMatch: string })).rejects.toBeInstanceOf(BadRequestError)
      })
      expect(api.requests).toHaveLength(0)
    },
  )
})
