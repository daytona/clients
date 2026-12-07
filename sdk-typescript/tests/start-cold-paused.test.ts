/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createHttpClient } from '../src/v2/http'
import { ConflictError } from '../src/v2/errors/DaytonaError'
import { clientAt } from './helpers/client'
import { createSandbox } from './helpers/sandbox'
import { startFakeApi } from './networkPolicyTestServer'

function detail(status: string, sandboxClass: string) {
  return {
    id: 'sbx', class: sandboxClass, status, persistent: true, name: 'sbx',
    cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, region_id: '', port_map: [],
  }
}

// Through the client (events off), the wait after the one request reads in
// batches (`GET /sandboxes/batch-wait`), and a macOS sandbox a batched read
// reports started is read once more for its boot mode and reservation. A
// handle built with no events hub polls the sandbox itself.
type Entry = 'handle' | 'client-handle' | 'client-id'

// The full read of a macOS sandbox that came up carries the boot mode and
// the reservation; a batched read's item does not.
function macosRunning(sandboxClass: string, bootMode: string) {
  return sandboxClass === 'macos' ? { ...detail('running', sandboxClass), mac_boot_mode: bootMode, reservation_id: 'rsv-1' } : detail('running', sandboxClass)
}

/** The wait's answer: an item of a batched read, or the handle's own full poll read. */
function runningAnswer(sandboxClass: string, entry: Entry, bootMode: string) {
  return { status: 200, body: entry === 'handle' ? macosRunning(sandboxClass, bootMode) : detail('running', sandboxClass) }
}

function macosReadAfterStarted(sandboxClass: string, entry: Entry, bootMode = 'cold') {
  return sandboxClass === 'macos' && entry !== 'handle' ? [{ status: 200, body: macosRunning(sandboxClass, bootMode) }] : []
}

/** A macOS handle took the boot mode and reservation of the sandbox that came up. */
function expectMacMetadata(sandbox: ReturnType<typeof createSandbox>, sandboxClass: string, entry: Entry, bootMode: string): void {
  if (sandboxClass !== 'macos' || entry === 'client-id') return
  expect(sandbox.macBootMode).toBe(bootMode)
  expect(sandbox.reservationId).toBe('rsv-1')
}

function waitRead(entry: Entry): string {
  return entry === 'handle' ? '/sandboxes/sbx' : '/sandboxes/batch-wait'
}

function readAfterStarted(sandboxClass: string, entry: Entry): string[][] {
  return sandboxClass === 'macos' && entry !== 'handle' ? [['GET', '/sandboxes/sbx']] : []
}

describe.each(['linux', 'macos'])('cold start on %s', (sandboxClass) => {
  describe.each(['handle', 'client-handle', 'client-id'] as const)('through %s', (entry) => {
    it.each(['paused', 'stopped', 'running', 'booting', 'stopping', 'pausing', 'pending', 'creating'])('submits before observing when the cached state is %s', async (status) => {
      // Given cached metadata that must not determine whether start is sent.
      const api = await startFakeApi([
        { status: 202, body: {} },
        runningAnswer(sandboxClass, entry, 'cold'),
        ...macosReadAfterStarted(sandboxClass, entry),
      ])
      const root = clientAt(api.url, { events: { enabled: false } })
      const sandbox = createSandbox(detail(status, sandboxClass), createHttpClient(api.url))
      try {
        // When starting through the handle or the client's by-ID wrapper.
        if (entry === 'handle') await sandbox.start()
        else await root.v2.start(entry === 'client-id' ? 'sbx' : sandbox)
        // Then both resting states use cold start, never memory-preserving resume.
        expect(api.requests.map(({ method, path }) => [method, path.split('?')[0]])).toEqual([
          ['POST', '/sandboxes/sbx/start'], ['GET', waitRead(entry)], ...readAfterStarted(sandboxClass, entry),
        ])
        if (entry === 'handle') expect(sandbox.state).toBe('started')
        expectMacMetadata(sandbox, sandboxClass, entry, 'cold')
      } finally {
        await root.close()
        await api.close()
      }
    })

    it('keeps waiting when a cold start from paused observes stopped', async () => {
      // Given an accepted cold start whose first read still shows stopped.
      const api = await startFakeApi([
        { status: 202, body: {} },
        { status: 200, body: detail('stopped', sandboxClass) },
        { status: 200, body: detail('running', sandboxClass) },
        ...macosReadAfterStarted(sandboxClass, entry),
      ])
      const root = clientAt(api.url, { events: { enabled: false } })
      const sandbox = createSandbox('sbx', createHttpClient(api.url))
      try {
        // When awaiting cold-start completion.
        if (entry === 'handle') await sandbox.start()
        else await root.v2.start(entry === 'client-id' ? 'sbx' : sandbox)
        // Then stopped is not resume's terminal failure; the running read completes.
        expect(api.requests.map(({ method, path }) => [method, path.split('?')[0]])).toEqual([
          ['POST', '/sandboxes/sbx/start'], ['GET', waitRead(entry)], ['GET', waitRead(entry)], ...readAfterStarted(sandboxClass, entry),
        ])
        if (entry === 'handle') expect(sandbox.state).toBe('started')
      } finally {
        await root.close()
        await api.close()
      }
    })

    it('surfaces a failed cold start without attempting resume', async () => {
      // Given a paused sandbox whose accepted start subsequently fails.
      const api = await startFakeApi([
        { status: 202, body: {} },
        { status: 200, body: { ...detail('failed', sandboxClass), error: 'boot failed' } },
      ])
      const root = clientAt(api.url, { events: { enabled: false } })
      const sandbox = createSandbox('sbx', createHttpClient(api.url))
      try {
        // When starting through either public entry point.
        const pending = entry === 'handle' ? sandbox.start() : root.v2.start(entry === 'client-id' ? 'sbx' : sandbox)
        // Then the boot failure remains observable, with no resume fallback.
        await expect(pending).rejects.toMatchObject({ state: 'error', rawState: 'failed', operation: 'start' })
        expect(api.requests.filter(({ method }) => method === 'POST').map(({ path }) => path)).toEqual(['/sandboxes/sbx/start'])
      } finally {
        await root.close()
        await api.close()
      }
    })

    it.each(['paused', 'stopped', 'running', 'booting', 'stopping', 'pausing'])('propagates a start conflict without reading when cached %s', async (status) => {
      // Given the API refuses start, including for an already running sandbox.
      const api = await startFakeApi([
        { status: 409, body: { code: 'CONFLICT', source: 'API', message: 'start refused' } },
      ])
      const root = clientAt(api.url, { events: { enabled: false } })
      const sandbox = createSandbox(detail(status, sandboxClass), createHttpClient(api.url))
      try {
        // When start is submitted through either client form or the handle.
        const pending = entry === 'handle' ? sandbox.start() : root.v2.start(entry === 'client-id' ? 'sbx' : sandbox)
        // Then its typed refusal is not replaced, swallowed or followed by a read.
        await expect(pending).rejects.toBeInstanceOf(ConflictError)
        await expect(pending).rejects.toMatchObject({ statusCode: 409, code: 'CONFLICT', source: 'API', message: 'start refused' })
        expect(api.requests.map(({ method, path }) => [method, path])).toEqual([['POST', '/sandboxes/sbx/start']])
      } finally {
        await root.close()
        await api.close()
      }
    })

    it('still preserves memory by requesting resume explicitly', async () => {
      // Given a paused sandbox that can restore its saved memory.
      const api = await startFakeApi([
        { status: 202, body: {} },
        runningAnswer(sandboxClass, entry, 'restored'),
        ...macosReadAfterStarted(sandboxClass, entry, 'restored'),
      ])
      const root = clientAt(api.url, { events: { enabled: false } })
      const sandbox = createSandbox(detail('paused', sandboxClass), createHttpClient(api.url))
      const resume = jest.spyOn(sandbox, 'resume')
      try {
        // When the caller explicitly resumes.
        if (entry === 'handle') await sandbox.resume()
        else await root.v2.resume(entry === 'client-id' ? 'sbx' : sandbox)
        // Then the memory-preserving route and its readiness wait remain unchanged.
        expect(api.requests.map(({ method, path }) => [method, path.split('?')[0]])).toEqual([
          ['POST', '/sandboxes/sbx/resume'], ['GET', waitRead(entry)], ...readAfterStarted(sandboxClass, entry),
        ])
        expect(resume).toHaveBeenCalledTimes(entry === 'client-id' ? 0 : 1)
        if (entry === 'handle') expect(sandbox.state).toBe('started')
        expectMacMetadata(sandbox, sandboxClass, entry, 'restored')
      } finally {
        resume.mockRestore()
        await root.close()
        await api.close()
      }
    })

    it('does not fall back to cold start when resume refuses a stopped sandbox', async () => {
      // Given a stopped sandbox and the API's paused-only resume refusal.
      const api = await startFakeApi([
        { status: 409, body: { code: 'CONFLICT', source: 'API', message: 'sandbox is not paused' } },
      ])
      const root = clientAt(api.url, { events: { enabled: false } })
      const sandbox = createSandbox(detail('stopped', sandboxClass), createHttpClient(api.url))
      try {
        // When the caller requests resume, not start.
        const pending = entry === 'handle' ? sandbox.resume() : root.v2.resume(entry === 'client-id' ? 'sbx' : sandbox)
        // Then the server's refusal propagates without a destructive fallback.
        await expect(pending).rejects.toMatchObject({ statusCode: 409, code: 'CONFLICT', source: 'API' })
        expect(api.requests.map(({ method, path }) => [method, path])).toEqual([['POST', '/sandboxes/sbx/resume']])
      } finally {
        await root.close()
        await api.close()
      }
    })
  })
})
