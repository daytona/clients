#!/usr/bin/env -S npx tsx
/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { randomUUID } from 'node:crypto'
import { Daytona } from '../sdk-typescript/src/index'
import { DaytonaError, FeatureNotEnabledError, ImageBuilder, NotFoundError, RequestTimeoutError, UnsupportedOperationError, type Image, type ProcessInfo, type Sandbox } from '../sdk-typescript/src/v2/index'

const run = randomUUID().replace(/-/g, '').slice(0, 8)
const image = process.env.SMOKE_IMAGE ?? 'python:3.12-slim'
// Runs the Windows lane; without it, or without Windows access, the lane is a SKIP.
const windowsImage = process.env.SMOKE_WINDOWS_IMAGE
const name = `daytona-ts-${run}`
const dockerName = `daytona-ts-df-${run}`
// Labels every sandbox of this run carries, so teardown can find one whose
// create threw after the server accepted it. Teardown deletes only what this
// run created: the sandboxes and images it tracked, and sandboxes with these labels.
const runLabels = { purpose: 'tssdk-e2e', 'e2e-run': run }
// How long teardown polls search for such a sandbox after an aborted run.
const untrackedSearchSeconds = 10
const dockerfile = `FROM ${image}\nRUN echo daytona-built-${run} > /etc/daytona-marker\n`
const keep = !!process.env.DAYTONA_KEEP
const skipToolbox = !!process.env.DAYTONA_SKIP_TOOLBOX
// Skips the Dockerfile build + boot (reported as SKIP, never PASS) on
// deployments without image builds.
const skipDockerfile = !!process.env.DAYTONA_SKIP_DOCKERFILE
const boxes: Sandbox[] = []
const images: Image[] = []
let pass = 0
let fail = 0
let skipped = 0
const apiKey = process.env.DAYTONA_API_KEY

if (!apiKey) {
  console.error('DAYTONA_API_KEY is required (create a project API key in the Daytona dashboard)')
  process.exit(2)
}

// The v2 client reads DAYTONA_V2_API_URL itself (default: https://api.daytona.com).

const daytona = new Daytona({
  apiKey,
}).v2

// Checks a search route, and skips it when the API key lacks the permission.
async function probeSearch(label: string, run: () => Promise<boolean>): Promise<void> {
  try {
    check(label, await run())
  } catch (error) {
    if (!(error instanceof DaytonaError && error.statusCode === 403 && (error.code === 'FORBIDDEN' || error.message.includes('permission')))) throw error
    skipped++
    console.log(`SKIP ${label} (not available to this API key: ${error.message})`)
  }
}

function check(label: string, condition: boolean, detail = ''): void {
  if (condition) {
    pass++
    console.log(`PASS ${label}${detail ? ` (${detail})` : ''}`)
  } else {
    fail++
    console.log(`FAIL ${label}${detail ? ` (${detail})` : ''}`)
  }
}

async function listIncludes(box: Sandbox, timeoutSeconds = 30): Promise<boolean> {
  const deadline = Date.now() + timeoutSeconds * 1000
  for (;;) {
    const page = await daytona.list()
    if (page.items.some((item) => item.id === box.id || (box.name !== undefined && item.name === box.name))) return true
    if (Date.now() >= deadline) return false
    await new Promise((resolve) => setTimeout(resolve, 1000))
  }
}

// One `images.get({ wait: 'ready' })` with the whole budget: it repeats the
// server's long poll and returns the image once it settles (`ready`, `failed`
// or `error`), or throws `RequestTimeoutError` when the budget runs out,
// reported here as a failed check.
async function waitReady(imageId: string, timeoutSeconds = 900): Promise<string> {
  try {
    return (await daytona.images.get(imageId, { wait: 'ready', timeoutSeconds })).status
  } catch (error) {
    if (error instanceof RequestTimeoutError) return `not settled within ${timeoutSeconds} s`
    throw error
  }
}

async function expectError(label: string, fn: () => Promise<unknown>, status?: number): Promise<void> {
  try {
    await fn()
    check(label, false, 'expected error, got success')
  } catch (error) {
    const got = error instanceof DaytonaError ? error.statusCode : undefined
    check(label, status === undefined || got === status, `status=${got}`)
  }
}

/** Create, use and delete a Windows sandbox, where the account can. */
async function windowsLane(): Promise<void> {
  if (!windowsImage) {
    skipped++
    console.log('SKIP windows sandbox (SMOKE_WINDOWS_IMAGE is not set)')
    return
  }
  let box: Sandbox
  try {
    box = await daytona.createWindows(windowsImage, { name: `daytona-ts-win-${run}`, labels: runLabels, waitSeconds: 900 })
  } catch (error) {
    if (!(error instanceof FeatureNotEnabledError)) throw error
    skipped++
    console.log(`SKIP windows sandbox (not enabled for this organization: ${error.message})`)
    return
  }
  boxes.push(box)
  check('windows sandbox started', box.state === 'started', box.id)
  check('windows sandbox class', (await daytona.get(box.id)).sandboxClass === 'windows')
  if (!skipToolbox && box.state === 'started') {
    const result = await box.process.run('echo daytona-windows')
    check('windows process.run', result.exitCode === 0 && result.output.includes('daytona-windows'), result.output.trim())
  }
}

async function main(): Promise<number> {
  let aborted = true
  try {
    const pulled = await daytona.images.pull(image, { name })
    images.push(pulled)
    check('image pull accepted', !!pulled.id && pulled.name === name)
    let built: Image | undefined
    if (skipDockerfile) {
      skipped++
      console.log('SKIP dockerfile image build + boot (DAYTONA_SKIP_DOCKERFILE)')
    } else {
      built = await daytona.images.build(ImageBuilder.fromDockerfile(dockerfile), { name: dockerName })
      images.push(built)
      check('dockerfile image accepted', !!built.id && built.name === dockerName)
    }
    const listed = await daytona.images.list()
    check('images list returns array', Array.isArray(listed.items))
    for (const entry of built ? [pulled, built] : [pulled]) {
      const status = await waitReady(entry.id)
      check(`image ${entry.name} ready`, status === 'ready', status)
    }

    const box = await daytona.create(name, { name: `daytona-ts-box-${run}`, labels: runLabels })
    boxes.push(box)
    check('sandbox started', box.state === 'started', box.id)
    if (built) {
      const dockerBox = await daytona.create(dockerName, { name: `daytona-ts-df-box-${run}`, labels: runLabels })
      boxes.push(dockerBox)
      check('dockerfile sandbox started', dockerBox.state === 'started', dockerBox.id)
      if (!skipToolbox && dockerBox.state === 'started') {
        const marker = await dockerBox.process.run('cat /etc/daytona-marker')
        check('dockerfile image marker', marker.exitCode === 0 && marker.output.includes(`daytona-built-${run}`), marker.output.trim())
      }
    }
    check('get(id)', (await daytona.get(box.id)).id === box.id)
    // list() reads search where the deployment serves it: eventually
    // consistent, so poll briefly. Match the name too, as a search item can
    // carry the id in another (region-tagged) form.
    check('list includes sandbox', await listIncludes(box))
    await probeSearch('secret search', async () => (await daytona.secrets.search({ limit: 1 })).total >= 0)
    await probeSearch('volume search', async () => (await daytona.volumes.search({ limit: 1 })).total >= 0)

    if (!skipToolbox && box.state === 'started') {
      const result = await box.process.run('echo daytona-$((6*7))')
      check('process.run', result.exitCode === 0 && result.output.includes('daytona-42'), result.output.trim())

      // Given two blocked roots sharing a tag and one independent root.
      const tag = `sdk-ts-${run}`
      const otherTag = `sdk-ts-other-${run}`
      const first = await box.process.start('read line', { stdin: 'open', tag })
      const second = await box.process.start('read line', { stdin: 'open', tag })
      const unrelated = await box.process.start('read line', { stdin: 'open', tag: otherTag })
      const tagged = await box.process.list({ tag })
      const taggedIds = new Set(tagged.items.map((entry: ProcessInfo): string => entry.id))
      check('process.list filters shared tag', taggedIds.size === 2 && taggedIds.has(first.id) && taggedIds.has(second.id)
        && tagged.items.every((entry: ProcessInfo): boolean => entry.tag === tag))
      const other = await box.process.list({ tag: otherTag })
      check('process.list filters unrelated tag', other.items.length === 1 && other.items[0]?.id === unrelated.id)

      // A tagged command that leaves a detached child behind and exits.
      await box.process.run(`setsid sh -c 'echo $$ > /tmp/dtn-tag-${run}; exec sleep 300' >/dev/null 2>&1 & sleep 0.5`, { tag })
      const detached = (await box.process.run(`cat /tmp/dtn-tag-${run}`)).output.trim()
      check('detached child started', /^\d+$/.test(detached), JSON.stringify(detached))

      // When the shared tag is killed, both roots exit but the other can finish.
      // A sandbox without process containment refuses the tag-wide kill.
      let killed: Set<string> | undefined
      try {
        killed = new Set(await box.process.killAll({ tag, timeoutSeconds: 10 }))
      } catch (error) {
        if (!(error instanceof UnsupportedOperationError)) throw error
        skipped++
        console.log('SKIP process.killAll tag-kill checks (no process containment on this sandbox)')
        for (const root of [first, second, unrelated]) await root.kill()
        // Without containment kill() does not reach the detached child either.
        if (detached) await box.process.run(`kill -9 ${detached} 2>/dev/null; true`)
      }
      if (killed) {
        check('process.killAll returns root ids', killed.has(first.id) && killed.has(second.id))
        const alive = await box.process.run(`kill -0 ${detached} 2>/dev/null && echo alive || echo gone`)
        check('detached descendant killed', alive.output.trim() === 'gone', detached)
        for (const root of [first, second]) {
          const stopped = await root.wait({ timeoutSeconds: 5 })
          check('tagged root killed', stopped.reason === 'signaled' && stopped.signal === 'KILL', root.id)
        }
        await unrelated.writeStdin('finish\n') // read returns; the root exits 0
        const survivor = await unrelated.wait({ timeoutSeconds: 5 })
        check('unrelated root completes normally', survivor.reason === 'exited' && survivor.exitCode === 0)

        // A fresh command with the killed tag is new work, not fenced out.
        const reused = await box.process.run('echo tag-reused', { tag, timeoutSeconds: 5 })
        check('process tag reusable', reused.exitCode === 0 && reused.output.includes('tag-reused'))
      }
    }

    await windowsLane()

    await expectError('create(unknown image) 404', () => daytona.create(`no-such-${run}`), 404)
    aborted = false
  } finally {
    if (!keep) await teardown(aborted)
  }
  console.log(`${pass} passed, ${fail} failed, ${skipped} skipped`)
  return fail === 0 ? 0 : 1
}

async function teardown(aborted: boolean): Promise<void> {
  let undeleted = 0
  for (const box of boxes) {
    try {
      await daytona.delete(box)
    } catch (error) {
      console.error(`sandbox ${box.id} delete failed: ${errorText(error)}`)
      fail++
      undeleted++
    }
  }
  for (const box of await untrackedBoxes(aborted)) {
    try {
      await daytona.delete(box)
    } catch (error) {
      if (error instanceof NotFoundError) continue // a create that threw may also have failed on the server
      console.error(`untracked sandbox ${box.id} of this run delete failed: ${errorText(error)}`)
      fail++
      undeleted++
    }
  }
  // Image references can still be releasing after sandbox deletion has
  // completed; retry conflicts for a bounded time.
  for (const entry of images) {
    for (let attempt = 0; attempt < 60; attempt++) {
      try {
        await daytona.images.delete(entry.id)
        break
      } catch (error) {
        const status = error instanceof DaytonaError ? error.statusCode : undefined
        if (status !== 409 || attempt === 59) {
          const held = undeleted > 0 ? ' (a sandbox of this run did not finish deleting, see above)' : ''
          console.error(`image ${entry.name} delete failed${held}: ${errorText(error)}`)
          fail++
          break
        }
        await new Promise((resolve) => setTimeout(resolve, 2000))
      }
    }
  }
}

// Best effort: sandboxes of this run that `boxes` misses, i.e. a create that
// threw after the server accepted it. Found by the run's labels, so never
// another run's. Search trails writes by a few seconds, so after an aborted
// run it polls briefly; a failed search is reported and skipped.
async function untrackedBoxes(aborted: boolean): Promise<Sandbox[]> {
  // Match names too: a search item can carry the id in another (region-tagged) form.
  const tracked = new Set(boxes.flatMap((box) => (box.name === undefined ? [box.id] : [box.id, box.name])))
  const deadline = Date.now() + (aborted ? untrackedSearchSeconds * 1000 : 0)
  for (;;) {
    let found: readonly Sandbox[]
    try {
      found = (await daytona.search({ labels: runLabels, limit: 50 })).items
    } catch (error) {
      console.error(`search for this run's sandboxes failed, skipped: ${errorText(error)}`)
      return []
    }
    const untracked = found.filter((box) => !tracked.has(box.id) && !(box.name !== undefined && tracked.has(box.name))
      && box.state !== 'destroying' && box.state !== 'destroyed')
    if (untracked.length > 0 || Date.now() >= deadline) return untracked
    await new Promise((resolve) => setTimeout(resolve, 1000))
  }
}

function errorText(error: unknown): string {
  return error instanceof Error ? error.message : String(error)
}

main().then((code) => process.exit(code)).catch((error) => {
  console.error(error)
  process.exit(1)
})
