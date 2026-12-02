/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import type { AxiosInstance } from 'axios'
import { WaitHub, targetPredicate } from '../src/v2/events'
import { NotFoundError, SandboxTerminalStateError, ServiceUnavailableError } from '../src/v2/errors/DaytonaError'
import type { Sandbox } from '../src/v2/Sandbox'
import type { SandboxDto, SandboxState } from '../src/v2/types'
import { createSandbox } from './helpers/sandbox'

// A terminal state the events hub reports that is not a wait's target is
// confirmed by one plain read of the sandbox, whether a live frame reported
// it or the hub already held it when the wait began: a target state returns,
// a terminal state no lag can show (or the reported one again) throws with
// the read's state and reason, and any other state means the report was
// provisional, so the wait goes on, and frames repeating it decide nothing.
// The hub can report a state it held before the new request's frames arrive:
// an `error` from an earlier wait, while a DELETE already moves the sandbox to
// `destroying`. The Python twin is tests/test_terminal_report.py.

const ID = 'abc-regiona'

class FakeWebSocket {
  readyState = 1
  onopen: ((ev: Event) => void) | null = null
  onmessage: ((ev: MessageEvent) => void) | null = null
  onerror: ((ev: Event) => void) | null = null
  onclose: ((ev: CloseEvent) => void) | null = null
  readonly sent: string[] = []

  send(data: string): void {
    this.sent.push(data)
  }

  close(code = 1000): void {
    if (this.readyState === 3) return
    this.readyState = 3
    this.onclose?.({ code, reason: '', wasClean: code === 1000 } as CloseEvent)
  }

  frame(type: string, status: string, version: number, error?: string): void {
    this.onmessage?.({ data: JSON.stringify({ type, id: ID, status, version, error }) } as MessageEvent)
  }

  inject(frame: Record<string, unknown>): void {
    this.onmessage?.({ data: JSON.stringify(frame) } as MessageEvent)
  }

  subscribes(): number {
    return this.sent.filter((data) => (JSON.parse(data) as { type?: string }).type === 'subscribe').length
  }
}

function detail(id: string, status: string): SandboxDto {
  return { id, class: 'linux', name: id, status, cpu: 1, cores_max: 1, memory_mib: 1024, disk_mib: 1024, port_map: [], region_id: 'regiona' } as unknown as SandboxDto
}

async function until(condition: () => boolean): Promise<void> {
  const end = Date.now() + 5_000
  while (!condition()) {
    if (Date.now() > end) throw new Error('condition not met in time')
    await new Promise((resolve) => setTimeout(resolve, 2))
  }
}

interface Held {
  readonly hub: WaitHub
  readonly ws: FakeWebSocket
  readonly api: AxiosInstance
  readonly sandbox: Sandbox
  readonly reads: () => number
  close(): Promise<void>
}

/** A hub that holds `state` for the sandbox from an earlier wait (a background waiter keeps the subscription). */
/** `readStatus` is what the confirming read answers (`gone`: a 404). */
async function holding(state: string, readStatus = 'running', readReason?: string): Promise<Held> {
  const ws = new FakeWebSocket()
  let reads = 0
  const api = {
    defaults: { timeout: 30_000 },
    post: jest.fn(async () => ({ data: { ticket: 't', subprotocol: 'daytona.events.v1' }, headers: {} })),
    delete: jest.fn(async () => ({ data: {}, headers: {} })),
    get: jest.fn(async (url: string) => {
      reads += 1
      if (readStatus === 'gone') throw new NotFoundError('gone', { statusCode: 404, code: 'NOT_FOUND' })
      const item = { ...detail(ID, readStatus), error: readReason }
      return { data: url === '/sandboxes/batch-wait' ? { sandboxes: [item] } : item, headers: {} }
    }),
  } as unknown as AxiosInstance
  const hub = new WaitHub('https://api.test', 'key', { enabled: true, reconcileIntervalMs: 0 }, () => ws as unknown as WebSocket, api, { subscribeFlushMs: 5, staleSweepTickMs: 0, finalCheckReserveMs: 0 })
  const keeper = hub.wait(ID, targetPredicate(new Set<SandboxState>(['destroyed']), new Set()), { timeout: 60_000 }).catch(() => undefined)
  await until(() => ws.subscribes() === 1)
  ws.frame('snapshot', state, 1, 'an earlier failure')
  await new Promise((resolve) => setTimeout(resolve, 5))
  const sandbox = createSandbox({ id: ID, class: 'linux', status: 'running', region_id: 'regiona' }, api, undefined, 'key', undefined, {}, undefined, undefined, hub)
  return {
    hub, ws, api, sandbox,
    reads: () => reads,
    close: async () => {
      await hub.detach()
      await keeper
    },
  }
}

let savedEnv: string | undefined
beforeEach(() => {
  savedEnv = process.env['DAYTONA_SANDBOX_EVENTS']
  delete process.env['DAYTONA_SANDBOX_EVENTS']
})
afterEach(() => {
  jest.restoreAllMocks()
  if (savedEnv === undefined) delete process.env['DAYTONA_SANDBOX_EVENTS']
  else process.env['DAYTONA_SANDBOX_EVENTS'] = savedEnv
})

it('waits on after a held error a read shows deleting, until the delete finishes', async () => {
  const held = await holding('failed', 'deleting')
  try {
    const deleting = held.sandbox.delete({ timeoutSeconds: 10 })
    // The held `error` is confirmed by one read, which shows the deletion
    // going on: the report was stale.
    await until(() => held.reads() === 1)
    held.ws.frame('event', 'deleted', 3)
    await deleting
    expect(held.sandbox.state).toBe('destroyed')
    expect(held.reads()).toBe(1)
  } finally {
    await held.close()
  }
})

it('ends a delete when the confirming read finds the sandbox gone', async () => {
  const held = await holding('failed', 'gone')
  try {
    await held.sandbox.delete({ timeoutSeconds: 10 })
    expect(held.sandbox.state).toBe('destroyed')
    expect(held.reads()).toBe(1)
  } finally {
    await held.close()
  }
})

it.each([
  ['failed', 'deletion did not finish'],
  ['lost', undefined],
] as const)('throws with the read\'s state when it confirms the error (%s)', async (confirmed, reason) => {
  const held = await holding('failed', confirmed, reason)
  try {
    const error = await held.sandbox.wait({ until: 'destroyed', timeoutSeconds: 10 }).catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).toMatchObject({ state: 'error', rawState: confirmed })
    expect((error as { reason?: string }).reason).toBe(reason)
    expect([held.sandbox.state, held.sandbox.rawState, held.sandbox.error]).toEqual(['error', confirmed, reason])
    expect(held.reads()).toBe(1)
  } finally {
    await held.close()
  }
})

it('waits on after a held terminal state a read shows booting, until started', async () => {
  const held = await holding('lost', 'booting')
  try {
    const waiting = held.sandbox.wait({ until: 'started', timeoutSeconds: 10 })
    await until(() => held.reads() === 1)
    // A frame repeating the refuted report decides nothing.
    held.ws.frame('snapshot', 'lost', 1)
    held.ws.frame('event', 'running', 3)
    await waiting
    expect(held.sandbox.state).toBe('started')
    expect(held.reads()).toBe(1)
  } finally {
    await held.close()
  }
})

it('takes a held state before a pause as its failure only once a read shows it', async () => {
  // For a pause, `started` is the failure state and also the state before it:
  // the hub's held `running` is confirmed by one read first.
  const held = await holding('running', 'pausing')
  try {
    const pausing = held.sandbox.pause({ timeoutSeconds: 10 })
    await until(() => held.reads() === 1)
    held.ws.frame('event', 'paused', 3)
    await pausing
    expect(held.sandbox.state).toBe('paused')
    expect(held.reads()).toBe(1)
  } finally {
    await held.close()
  }
})

it('throws the report itself when its confirming read fails', async () => {
  const held = await holding('failed')
  ;(held.api.get as jest.Mock).mockImplementation(async () => {
    throw new ServiceUnavailableError('busy', { statusCode: 503, code: 'SERVICE_UNAVAILABLE' })
  })
  try {
    const error = await held.sandbox.wait({ until: 'started', timeoutSeconds: 10 }).catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).toMatchObject({ rawState: 'failed', reason: 'an earlier failure' })
  } finally {
    await held.close()
  }
})

it('confirms a terminal event during a wait with one read before it throws', async () => {
  const held = await holding('booting', 'failed')
  try {
    const waiting = held.sandbox.wait({ until: 'started', timeoutSeconds: 10 }).catch((caught: unknown) => caught)
    await until(() => held.ws.subscribes() === 1)
    held.ws.frame('event', 'failed', 2, 'the guest crashed')
    const error = await waiting
    expect(error).toMatchObject({ state: 'error', rawState: 'failed' })
    expect(held.reads()).toBe(1)
    expect((held.api.get as jest.Mock).mock.calls.map((call) => call[0])).toEqual([`/sandboxes/${ID}`])
  } finally {
    await held.close()
  }
})

it.each([['lost', 'failed'], ['failed', 'lost']] as const)('never labels a %s reason onto a %s report', async (read, reported) => {
  // A batched read showed `read` with its reason; a slim report of the other
  // wire status (the same public `error`) borrows nothing from it.
  const api = { defaults: { timeout: 30_000 }, post: jest.fn(), get: jest.fn() } as unknown as AxiosInstance
  const hub = new WaitHub('https://api.test', 'key', { enabled: true, reconcileIntervalMs: 0 }, () => new FakeWebSocket() as unknown as WebSocket, api)
  try {
    jest.spyOn(hub, 'wait').mockImplementation(async (id, _predicate, options) => {
      options?.onObserved?.({ state: 'error', rawState: read, reason: `${read} reason`, detail: { ...detail(id, read), error: `${read} reason` } })
      throw new SandboxTerminalStateError(id, 'error', { rawState: reported })
    })
    const sandbox = createSandbox({ id: ID, class: 'linux', status: 'booting' }, api, undefined, 'key', undefined, {}, undefined, undefined, hub)
    const error: unknown = await sandbox.wait({ until: 'started', timeoutSeconds: 5 }).catch((caught: unknown) => caught)
    expect(error).toMatchObject({ rawState: reported })
    expect((error as { reason?: string }).reason).toBeUndefined()
  } finally {
    await hub.detach()
  }
})

it('throws with the wire status and reason a batched read finds (events off)', async () => {
  process.env['DAYTONA_SANDBOX_EVENTS'] = '0'
  const ws = new FakeWebSocket()
  const api = {
    defaults: { timeout: 30_000 },
    post: jest.fn(),
    get: jest.fn(async () => ({ data: { sandboxes: [{ ...detail(ID, 'failed'), error: 'why' }] }, headers: {} })),
  } as unknown as AxiosInstance
  const hub = new WaitHub('https://api.test', 'key', { enabled: true, reconcileIntervalMs: 0 }, () => ws as unknown as WebSocket, api)
  try {
    const sandbox = createSandbox({ id: ID, class: 'linux', status: 'booting' }, api, undefined, 'key', undefined, {}, undefined, undefined, hub)
    const error: unknown = await sandbox.wait({ until: 'started', timeoutSeconds: 5 }).catch((caught: unknown) => caught)
    expect(error).toBeInstanceOf(SandboxTerminalStateError)
    expect(error).toMatchObject({ state: 'error', rawState: 'failed', reason: 'why' })
    expect((error as Error).message.endsWith(': why')).toBe(true)
    expect([sandbox.state, sandbox.rawState]).toEqual(['error', 'failed'])
    expect((api.get as jest.Mock).mock.calls.map((call) => call[0])).toEqual(['/sandboxes/batch-wait'])
  } finally {
    await hub.detach()
  }
})
