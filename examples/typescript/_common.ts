/*
 * Shared helpers for the Daytona TypeScript examples.
 *
 * Every example builds its `Daytona` client from the same environment
 * variables so they can all use the same Daytona deployment:
 *
 *     DAYTONA_V2_API_URL   Daytona API base         (default https://api.daytona.com;
 *                          regional endpoint or test environment)
 *     DAYTONA_API_KEY      bearer api key (dtn_...)  (required)
 *     DAYTONA_IMAGE        registry image sandboxes start from (default python:3.12-slim)
 */

import { createHash, randomUUID } from 'node:crypto'

import { Daytona, type DaytonaV2Client } from '@daytona/sdk'
import { NameConflictError, RequestTimeoutError, type Image, type Sandbox } from '@daytona/sdk/v2'

export const IMAGE = process.env.DAYTONA_IMAGE ?? 'python:3.12-slim'
/**
 * The project image IMAGE is registered as, shared by every example run. The
 * digest of the full reference keeps distinct references apart (the readable
 * part folds ':', '/' and '.' together).
 */
export function imageName(ref: string): string {
  const readable = ref.toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 40)
  return `examples-${readable}-${createHash('sha256').update(ref).digest('hex').slice(0, 8)}`
}
export const IMAGE_NAME = imageName(IMAGE)
/** How long a registering image may take to settle, as one budgeted wait. */
export const IMAGE_WAIT_SECONDS = 1200
// A CSPRNG, not Math.random(): the secrets example derives a demo secret
// value from RUN.
export const RUN = randomUUID().replace(/-/g, '').slice(0, 8)

const BOLD = '\x1b[1m'
const GREEN = '\x1b[32m'
const RED = '\x1b[31m'
const RESET = '\x1b[0m'

export const section = (title: string): void => console.log(`\n${BOLD}== ${title}${RESET}`)
export const info = (msg: string): void => console.log(`   .. ${msg}`)
export const pass = (msg: string): void => console.log(`   ${GREEN}PASS${RESET} ${msg}`)
export const fail = (msg: string): void => console.log(`   ${RED}FAIL${RESET} ${msg}`)
export const sleep = (s: number): Promise<void> => new Promise((r) => setTimeout(r, s * 1000))

/** The longest wait an example setting may ask for: one day, well inside the timer range. */
export const MAX_WAIT_SECONDS = 86_400
// Plain decimal notation only, as the Python examples accept: no blank, sign,
// hex, binary, underscores, "Infinity" or "NaN".
const DECIMAL = /^(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$/

/**
 * A duration in seconds from the environment variable `name` (`fallback` when
 * unset or empty); exits with code 2 on a value that is not a number from 0 to
 * MAX_WAIT_SECONDS.
 */
export function seconds(name: string, fallback: number): number {
  const raw = process.env[name] ?? ''
  if (raw === '') return fallback
  const text = raw.trim()
  const value = DECIMAL.test(text) ? Number(text) : Number.NaN
  if (!Number.isFinite(value) || value > MAX_WAIT_SECONDS) {
    console.error(`${name} must be a non-negative number of seconds, at most ${MAX_WAIT_SECONDS}, got ${JSON.stringify(raw)}`)
    process.exit(2)
  }
  return value
}

export function assertStarted(sandbox: Sandbox): void {
  if (sandbox.state === 'started') return
  const raw = sandbox.state === 'unknown' ? `, rawState=${sandbox.rawState ?? ''}` : ''
  const reason = sandbox.error ? `: ${sandbox.error}` : ''
  throw new Error(`sandbox ${sandbox.id} did not start (state=${sandbox.state}${raw})${reason}`)
}

/** Build the v2 client (the root's `.v2`) from the shared env vars, or exit with a hint. */
export function client(): DaytonaV2Client {
  const apiKey = process.env.DAYTONA_API_KEY
  if (!apiKey) {
    console.error('DAYTONA_API_KEY is required (mint a project API key from the dashboard)')
    process.exit(2)
  }
  // The root client has no URL field: the v2 client reads DAYTONA_V2_API_URL
  // itself and defaults to the Daytona API when it is unset.
  return new Daytona({
    apiKey,
  }).v2
}

async function registered(daytona: DaytonaV2Client): Promise<Image | undefined> {
  for await (const image of daytona.images.iter({ name: IMAGE_NAME })) if (image.name === IMAGE_NAME) return image
  return undefined
}

/**
 * The registered image to create sandboxes from. A sandbox is created from a
 * project image, not a registry reference: reuse IMAGE's registration when the
 * project has one (waiting while it registers), else register it
 * (`images.pull`, `POST /images`). A failed registration is deleted and
 * registered again.
 */
export async function sandboxImage(daytona: DaytonaV2Client): Promise<string> {
  let cause = 'no registration attempt finished'
  for (let attempt = 0; attempt < 3; attempt += 1) {
    let image = await registered(daytona)
    if (image === undefined) {
      info(`registering ${IMAGE} as image ${IMAGE_NAME}`)
      try {
        image = await daytona.images.pull(IMAGE, { name: IMAGE_NAME, wait: false })
      } catch (error) {
        if (error instanceof NameConflictError) continue // Another run registered it first: use that one.
        throw error
      }
    }
    if (!['ready', 'failed', 'error'].includes(image.status)) {
      // One wait over the whole budget: it repeats the server's long poll and
      // returns once the image settles, or throws RequestTimeoutError when the
      // budget runs out.
      try {
        image = await daytona.images.get(image.id, { wait: 'ready', timeoutSeconds: IMAGE_WAIT_SECONDS })
      } catch (error) {
        if (error instanceof RequestTimeoutError) throw new Error(`image ${IMAGE_NAME} did not settle within ${IMAGE_WAIT_SECONDS} s`)
        throw error
      }
    }
    if (image.status === 'ready') return IMAGE_NAME
    // A failed registration: report why, then register again.
    cause = image.error ?? `registration ${image.status}`
    info(`image ${IMAGE_NAME} failed: ${cause}; registering again`)
    await daytona.images.delete(image.id)
  }
  throw new Error(`could not register ${IMAGE} as image ${IMAGE_NAME}: ${cause}`)
}
