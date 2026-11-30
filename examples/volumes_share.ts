/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 *
 * Share a volume across sandboxes, and keep its data after they are deleted.
 *
 * Each sandbox works on its own copy of a volume, and its writes are saved to
 * the volume in the background. A running sandbox picks up other sandboxes'
 * changes only when it calls `sandbox.volumes.pull()`, and a new sandbox may
 * not see the latest writes yet either. So every reader checks for the data it
 * needs and pulls until it is there:
 *
 * 1. Sandboxes A and B mount the volume. A writes a file; B pulls until it sees it.
 * 2. B appends a line; A pulls until it sees it, so B's write is known to be
 *    saved. Then A and B are deleted.
 * 3. Sandbox C mounts the volume and pulls until it sees both writers' data.
 *
 * EXAMPLE_SYNC_TIMEOUT_SECONDS sets how long a reader keeps pulling (default 120), and
 * EXAMPLE_POLL_SECONDS sets the pause between pulls (default 3). Run from
 * examples:
 *
 *   DAYTONA_API_KEY=dtn_... npx tsx volumes_share.ts
 *
 * DAYTONA_V2_API_URL (a regional endpoint or test environment) defaults to https://api.daytona.com. DAYTONA_IMAGE defaults
 * to python:3.12-slim. Set DAYTONA_KEEP=1 to retain resources for inspection.
 */

import { randomUUID } from 'node:crypto'
import { Daytona, DaytonaError } from '@daytona/sdk'
import { ConflictError, ImageBuilder } from '@daytona/sdk/v2'
import type { Sandbox } from '@daytona/sdk/v2'
import { assertStarted } from './typescript/_common'

const IMAGE = process.env.DAYTONA_IMAGE ?? 'python:3.12-slim'
const KEEP = Boolean(process.env.DAYTONA_KEEP)
const RUN = randomUUID().replace(/-/g, '').slice(0, 8)
// A sandbox with a volume can take longer to delete when it wrote a lot.
const DELETE_TIMEOUT_SECONDS = 600
const READ = 'if [ -e /data/message.txt ]; then cat /data/message.txt; fi'
let pulls = 0
const sleep = (seconds: number): Promise<void> => new Promise((resolve) => setTimeout(resolve, seconds * 1000))

// A duration from the environment; exits on a value that is not a finite, non-negative number.
function seconds(name: string, fallback: number): number {
  const raw = process.env[name] ?? ''
  if (raw === '') return fallback
  const value = Number(raw)
  if (!Number.isFinite(value) || value < 0) {
    console.error(`${name} must be a non-negative number of seconds, got ${JSON.stringify(raw)}`)
    process.exit(2)
  }
  return value
}

/** How long a reader keeps pulling, and the pause between pulls, in seconds. */
interface Timing { readonly timeoutSeconds: number; readonly pollSeconds: number }

// Run a shell command and return trimmed stdout; throw if it exits non-zero.
async function sh(box: Sandbox, command: string): Promise<string> {
  const result = await box.process.run(command)
  const output = result.output.trim()
  if (result.exitCode !== 0) throw new Error(`${JSON.stringify(command)} failed (exit=${result.exitCode}): ${output}`)
  return output
}

// Read /data/message.txt, pulling the volume until it shows every marker or
// the timing's timeout passes; return what the sandbox last read.
async function pullUntil(box: Sandbox, volumeId: string, markers: string[], timing: Timing): Promise<string> {
  const deadline = performance.now() + timing.timeoutSeconds * 1000
  let requestId = `pull-${RUN}-${++pulls}`
  for (;;) {
    const contents = await sh(box, READ)
    if (markers.every((marker) => contents.includes(marker)) || performance.now() >= deadline) return contents
    // A pull waits at most this long (the sandbox holds it while the pull is pending).
    const hold = Math.min(30, Math.max((deadline - performance.now()) / 1000, 0))
    const result = await box.volumes.pull(volumeId, { requestId, timeoutSeconds: hold })
    console.log(`   pull into ${box.name ?? box.id}: ${result.rawStatus}`)
    // Keep the requestId while a pull is pending; a new one asks for the latest data.
    if (result.status !== 'pending') requestId = `pull-${RUN}-${++pulls}`
    if (result.status !== 'pulled') await sleep(Math.min(timing.pollSeconds, Math.max((deadline - performance.now()) / 1000, 0)))
  }
}

async function main(): Promise<number> {
  const timing: Timing = { timeoutSeconds: seconds('EXAMPLE_SYNC_TIMEOUT_SECONDS', 120), pollSeconds: seconds('EXAMPLE_POLL_SECONDS', 3) }
  const daytona = new Daytona({ apiKey: process.env.DAYTONA_API_KEY }).v2
  const volume = await daytona.volumes.create({ name: `shared-vol-${RUN}` })
  console.log(`volume id=${volume.id} name=${volume.name} status=${volume.status}`)
  const boxes: Sandbox[] = []
  let ok = true

  const newBox = async (name: string): Promise<Sandbox> => {
    const box = await daytona.createFromBuild(ImageBuilder.fromRegistry(IMAGE), {
      name: `${name}-${RUN}`, volumes: [{ volumeId: volume.id, mountPath: '/data' }],
      buildTimeoutSeconds: 240, waitSeconds: 240,
    })
    boxes.push(box)
    assertStarted(box)
    return box
  }

  try {
    console.log('1. sandbox A writes /data/message.txt; running sandbox B pulls until it sees it')
    const a = await newBox('vol-a')
    const b = await newBox('vol-b')
    const marker = `hello-from-A-${RUN}`
    await sh(a, `echo ${marker} > /data/message.txt`)
    const got = await pullUntil(b, volume.id, [marker], timing)
    if (got === marker) {
      console.log("PASS: B sees A's file")
    } else {
      console.log(`FAIL: B did not see A's data: ${JSON.stringify(got)}`)
      ok = false
    }

    console.log('2. B appends a line; A pulls until it sees it, then A and B are deleted')
    const markerB = `hello-from-B-${RUN}`
    await sh(b, `echo ${markerB} >> /data/message.txt`)
    // Another sandbox seeing B's line is what shows it was saved to the
    // volume; delete B only after that.
    const seen = await pullUntil(a, volume.id, [marker, markerB], timing)
    if (seen.includes(markerB)) {
      console.log("PASS: A sees B's line")
    } else {
      console.log(`FAIL: A did not see B's data: ${JSON.stringify(seen)}`)
      ok = false
    }
    for (const box of [a, b]) {
      await box.delete({ timeoutSeconds: DELETE_TIMEOUT_SECONDS })
      boxes.splice(boxes.indexOf(box), 1)
    }

    console.log("3. sandbox C mounts the volume and pulls until it sees both writers' data")
    const c = await newBox('vol-c')
    const contents = await pullUntil(c, volume.id, [marker, markerB], timing)
    if (contents.includes(marker) && contents.includes(markerB)) {
      console.log('PASS: C sees changes from both A and B after they were deleted')
    } else {
      console.log(`FAIL: C is missing a writer's data: ${JSON.stringify(contents)}`)
      ok = false
    }
  } finally {
    if (!KEEP) {
      for (const box of boxes) {
        try {
          await box.delete({ timeoutSeconds: DELETE_TIMEOUT_SECONDS })
        } catch (error) {
          if (!(error instanceof DaytonaError)) throw error
          console.log(`delete sandbox failed: ${error}`)
        }
      }
      // A volume stays attached for a few seconds after its last sandbox is
      // destroyed, and refuses deletion until then.
      for (let retry = 0; ; retry++) {
        try {
          await daytona.volumes.delete(volume.id, { idOnly: true })
          break
        } catch (error) {
          if (!(error instanceof ConflictError) || retry === 11) throw error
          console.log(`volume still attached, retrying: ${error}`)
          await sleep(5)
        }
      }
    }
  }
  console.log(ok ? 'SUCCESS' : 'FAILURE')
  return ok ? 0 : 1
}

main().then((code) => process.exit(code)).catch((error: unknown) => {
  console.error(error)
  process.exit(1)
})
