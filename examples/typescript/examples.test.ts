/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 *
 * Offline tests for the TypeScript examples. Each test runs one example in its
 * own process with test-support/fake-sdk.ts preloaded (the root client's
 * `.v2` becomes an in-memory fake) and asserts the exit code run-examples.sh
 * would see, plus what the example created and cleaned up. Run from examples:
 *
 *     node --import tsx --test typescript/examples.test.ts
 */

import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

import { IMAGE, IMAGE_NAME, IMAGE_WAIT_SECONDS, imageName } from './_common.js'
import type { Record, Scenario } from './test-support/fake-sdk.js'

const EXAMPLES = dirname(dirname(fileURLToPath(import.meta.url)))

function runExample(entry: string, scenario: Scenario = {}, env: { readonly [name: string]: string } = {}): { code: number | null; record: Record; output: string } {
  const dir = mkdtempSync(join(tmpdir(), 'daytona-example-'))
  const recordPath = join(dir, 'record.json')
  try {
    const child = spawnSync(
      process.execPath,
      ['--import', 'tsx', '--import', './typescript/test-support/fake-sdk.ts', entry],
      {
        cwd: EXAMPLES,
        encoding: 'utf8',
        env: {
          ...process.env,
          // DAYTONA_KEEP would make volumes_share skip its cleanup.
          DAYTONA_KEEP: '',
          DAYTONA_API_KEY: 'test-key',
          DAYTONA_IMAGE: IMAGE,
          EXAMPLE_FAKE_SCENARIO: JSON.stringify(scenario),
          EXAMPLE_FAKE_RECORD: recordPath,
          // A pull that never brings the data ends the wait quickly.
          EXAMPLE_SYNC_TIMEOUT_SECONDS: '2',
          EXAMPLE_RETRY_DELAY_SECONDS: '0',
          EXAMPLE_POLL_SECONDS: '0',
          ...env,
        },
        timeout: 60_000,
      },
    )
    const output = `${child.stdout}${child.stderr}`
    if (!existsSync(recordPath)) {
      throw new Error(`${entry} exited (status=${child.status}, signal=${child.signal}) before writing its record:\n${output}`)
    }
    const record = JSON.parse(readFileSync(recordPath, 'utf8')) as Record
    return { code: child.status, record, output }
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
}

const example = (name: string) => `typescript/${name}/index.ts`
const SECRET_NAME = /^EXAMPLE_API_KEY_[0-9A-F]{8}$/

for (const name of ['exec-command', 'file-operations', 'git', 'secrets-env', 'dynamic-build', 'dockerfile-sandbox', 'local-files', 'volumes', 'lifecycle', 'ci-job']) {
  test(`${name} skips work and cleans up when create returns a non-started sandbox`, () => {
    // Given an accepted create whose readiness wait did not finish.
    const scenario = { sandboxStates: ['creating'] }
    // When the real example runs through its public entrypoint.
    const { code, record } = runExample(example(name), scenario)
    // Then no commands run on that sandbox and acquisition is still cleaned up.
    assert.equal(code, 1)
    assert.equal(record.sandboxes.length, 1)
    assert.deepEqual(record.commands, [])
    assertCleanedUp(record)
    // The other resources the example acquired are cleaned up too.
    if (name === 'secrets-env') {
      assert.equal(record.secretSets.length, 1)
      assert.deepEqual(record.deletedSecrets, record.secretSets.map((set) => set.name))
    }
    if (name === 'volumes') {
      assert.equal(record.createdVolumes.length, 1)
      assert.deepEqual(record.deletedVolumes, record.createdVolumes)
    }
  })
}

for (const name of ['dynamic-build', 'dockerfile-sandbox']) test(`${name} skips a non-started second sandbox`, () => {
  // Given a first sandbox that starts and a second one still provisioning.
  const scenario = { sandboxStates: ['started', 'creating'] }
  // When running the multi-sandbox example.
  const { code, record } = runExample(example(name), scenario)
  // Then the second sandbox never receives a command, and both are deleted.
  assert.equal(code, 1)
  assert.equal(record.sandboxes.length, 2)
  assert.equal(record.commands.some((entry) => entry.sandboxId === record.sandboxes[1]), false)
  assertCleanedUp(record)
})

test('volume sharing skips a non-started sandbox and still deletes its resources', () => {
  // Given a volume-backed create that returns before readiness.
  const scenario = { sandboxStates: ['creating'] }
  // When running the persistence example.
  const { code, record } = runExample('volumes_share.ts', scenario)
  // Then no sandbox work runs and both sandbox and volume are cleaned up.
  assert.equal(code, 1)
  assert.equal(record.sandboxes.length, 1)
  assert.equal(record.createdVolumes.length, 1)
  assert.deepEqual(record.commands, [])
  assertCleanedUp(record)
  assert.deepEqual(record.deletedVolumes, record.createdVolumes)
})

function assertCleanedUp(record: Record): void {
  assert.deepEqual([...record.deletedSandboxes].sort(), [...record.sandboxes].sort())
}

for (const name of ['exec-command', 'file-operations', 'git', 'lifecycle', 'secrets-env', 'dynamic-build', 'local-files']) {
  test(`${name} succeeds against the fake SDK`, () => {
    const { code, record, output } = runExample(example(name))
    assert.equal(code, 0, output)
    assertCleanedUp(record)
  })
}

test('local-files builds with positional COPY sources when copying a directory and a file', () => {
  // Given the example's project directory and settings file.
  // When the real example submits its builder.
  const { code, record, output } = runExample(example('local-files'))
  // Then COPY reads the archived sources, not machine-local paths.
  assert.equal(code, 0, output)
  assert.equal(record.builtDockerfiles.length, 1)
  const [dockerfile] = record.builtDockerfiles
  assert.deepEqual(dockerfile.split('\n').filter((line) => line.startsWith('COPY ')), [
    'COPY [".daytona-context/1", "/app"]',
    'COPY [".daytona-context/2/settings.conf", "/etc/example/settings.conf"]',
  ])
  assertCleanedUp(record)
})

test('the test double reports a command\'s output as a stdout log frame', () => {
  const { code, output } = runExample('typescript/test-support/probe-logs.ts', { images: [[IMAGE, 'ready']] })
  assert.equal(code, 0, output)
  assert.match(output, /LOGS \[\["stdout","abc1234 add daytona-note"\]\]/)
})

test('registers the image once when the project lacks it', () => {
  const { code, record, output } = runExample(example('exec-command'))
  assert.equal(code, 0, output)
  assert.deepEqual(record.pulledImages, [{ ref: IMAGE, name: IMAGE_NAME }])
})

test('the fake images.get waits only when asked', () => {
  // As the SDK: get() without wait: 'ready' returns the image as it is now;
  // with it, the image once it settles (twin in test_examples.py).
  const { code, output } = runExample('typescript/test-support/image-get.ts', { images: [[IMAGE_NAME, 'pending', ['ready']]] })
  assert.equal(code, 0, output)
  assert.match(output, /^get: pending$/m)
  assert.match(output, /^get ready: ready$/m)
})

test('names distinct image references apart', () => {
  assert.match(IMAGE_NAME, /^examples-[a-z0-9-]+-[0-9a-f]{8}$/)
  const names = ['foo:bar', 'foo/bar', 'foo.bar'].map(imageName)
  assert.equal(new Set(names).size, 3, names.join(' '))
})

test('fails, rather than hangs, on a registration that never finishes', () => {
  const { code, record, output } = runExample(example('exec-command'), { images: [[IMAGE_NAME, 'pending', []]] })
  assert.equal(code, 1, output)
  assert.match(output, new RegExp(`image ${IMAGE_NAME} did not settle within ${IMAGE_WAIT_SECONDS} s`))
  assert.deepEqual(record.sandboxes, [])
})

test('reuses a registered image, and waits for one still registering', () => {
  for (const [status, waits] of [['ready', []], ['pending', ['ready']], ['pending', ['building', 'ready']]] as const) {
    const { code, record, output } = runExample(example('exec-command'), { images: [[IMAGE_NAME, status, [...waits]]] })
    assert.equal(code, 0, output)
    assert.deepEqual(record.pulledImages, [])
    // One budgeted wait for an image still registering, none for a ready one.
    assert.deepEqual(record.imageWaits, status === 'ready' ? [] : [{ wait: 'ready', timeoutSeconds: IMAGE_WAIT_SECONDS }])
  }
})

test('registers again over a registration that failed, before or during the wait', () => {
  for (const [status, waits] of [['failed', []], ['pending', ['failed']]] as const) {
    const { code, record, output } = runExample(example('exec-command'), { images: [[IMAGE_NAME, status, [...waits]]] })
    assert.equal(code, 0, output)
    assert.deepEqual(record.deletedImages, ['img-0'])
    assert.equal(record.pulledImages.length, 1)
  }
})

test('reports why the registration failed after its retries', () => {
  const { code, record, output } = runExample(example('exec-command'), { pullFails: 'manifest unknown' })
  assert.equal(code, 1, output)
  assert.match(output, new RegExp(`could not register .* as image ${IMAGE_NAME}: manifest unknown`))
  assert.equal(record.pulledImages.length, 3)
  assert.deepEqual(record.sandboxes, [])
})

test('uses the image another run registered first', () => {
  const { code, record, output } = runExample(example('exec-command'), { pullConflict: true })
  assert.equal(code, 0, output)
  assert.equal(record.pulledImages.length, 1)
})

// Each case names the FAIL line the injected failure must produce, so an
// unrelated crash (also exit 1) cannot pass the test.
for (const [name, override, reported] of [
  ['exec-command', ['Hello World from CMD', 1, ''], /FAIL.* command failed \(exit=1\)/],
  ['file-operations', ['script\\.sh$', 127, 'not found'], /FAIL.* the uploaded script failed \(exit=127\)/],
  ['git', ['command -v git', 100, 'apt failed'], /FAIL.* could not ensure git: apt failed/],
  ['lifecycle', ['Hello World from run', 2, ''], /FAIL.* run failed \(exit=2\)/],
] as const) {
  test(`${name} exits non-zero when its command fails`, () => {
    const { code, record, output } = runExample(example(name), { overrides: [[...override]] })
    assert.equal(code, 1, output)
    assert.match(output, reported)
    assertCleanedUp(record)
  })
}

test('build-logs fails when the failed build log is empty', () => {
  const { code, output } = runExample(example('build-logs'), {
    failBuildsContaining: 'intentional-build-failure-',
    emptyBuildLogs: true,
  })
  assert.equal(code, 1, output)
  assert.match(output, /FAIL.* the failed build's log was empty/)
})

test('build-logs reads the failed build through the error image id', () => {
  const { code, record, output } = runExample(example('build-logs'), { failBuildsContaining: 'intentional-build-failure-' })
  assert.equal(code, 0, output)
  assert.deepEqual(record.followedImages, ['img_failed'])
  assertCleanedUp(record)
})

test('build-logs fails when a deliberately broken build unexpectedly succeeds', () => {
  // Given: the fake accepts even the Dockerfile containing a failing command.
  // When: the example evaluates the failed-build demonstration.
  const { code, record, output } = runExample(example('build-logs'))
  // Then: accepting the broken build cannot produce a successful example run.
  assert.equal(code, 1, output)
  assert.match(output, /FAIL.* the deliberately broken build unexpectedly created/)
  assertCleanedUp(record)
})

test('build-logs does not pass partial output after a log read error', () => {
  const { code, output } = runExample(example('build-logs'), {
    failBuildsContaining: 'intentional-build-failure-',
    buildLogsThrowAfterOutput: true,
  })
  assert.equal(code, 1, output)
  assert.match(output, /FAIL.* the failed build's log could not be read: Error: stream interrupted/)
  assert.doesNotMatch(output, /PASS.* the failed build's log contains/)
})

test('exec-command exits non-zero when the interpreter run fails', () => {
  const { code, output } = runExample(example('exec-command'), { interpreterExitCode: 1 })
  assert.equal(code, 1, output)
  assert.match(output, /FAIL.* code failed \(exit=1, error=none\)/)
})

test('exec-command exits non-zero when the interpreter code raises', () => {
  const { code, output } = runExample(example('exec-command'), { interpreterError: 'NameError' })
  assert.equal(code, 1, output)
  assert.match(output, /FAIL.* code failed \(exit=0, error=NameError\)/)
})

test('secrets-env uses a run-scoped secret it never overwrites, and deletes it', () => {
  const { code, record, output } = runExample(example('secrets-env'))
  assert.equal(code, 0, output)
  assert.equal(record.secretSets.length, 1)
  const [{ name, ifNotExists }] = record.secretSets
  assert.match(name, SECRET_NAME)
  assert.equal(ifNotExists, true)
  assert.deepEqual(record.deletedSecrets, [name])
})

for (const [label, scenario, reported] of [
  ['an env var mismatch', { overrides: [['"\\$LOG_LEVEL"', 0, 'info']] }, /FAIL.* \$LOG_LEVEL = "info" \(expected "debug", exit=0\)/],
  ['a failed env var read', { overrides: [['"\\$LOG_LEVEL"', 1, 'debug']] }, /FAIL.* \$LOG_LEVEL = "debug" \(expected "debug", exit=1\)/],
  ['a leaked secret', { leakSecrets: true }, /FAIL.* leaked the real secret value/],
  ['a missing placeholder', { overrides: [['"\\$EXAMPLE_API_KEY_', 0, '']] }, /FAIL.* is not set inside the sandbox/],
  ['a failed secret read', { overrides: [['"\\$EXAMPLE_API_KEY_', 1, 'x']] }, /FAIL.* reading \$EXAMPLE_API_KEY_\w+ failed \(exit=1\)/],
] as [string, Scenario, RegExp][]) {
  test(`secrets-env exits non-zero on ${label}`, () => {
    const { code, record, output } = runExample(example('secrets-env'), scenario)
    assert.equal(code, 1, output)
    assert.match(output, reported)
    assert.equal(record.deletedSecrets.length, 1)
    assert.match(record.deletedSecrets[0], SECRET_NAME)
  })
}

test('secrets-env deletes its secret when listing fails', () => {
  const { code, record, output } = runExample(example('secrets-env'), { secretIterThrows: 'list failed' })
  assert.equal(code, 1, output)
  assert.match(output, /list failed/)
  assert.equal(record.deletedSecrets.length, 1)
  assert.match(record.deletedSecrets[0], SECRET_NAME)
})

test('secrets-env fails when it cannot delete its secret', () => {
  const { code, output } = runExample(example('secrets-env'), { secretDeleteThrows: 'delete failed' })
  assert.equal(code, 1, output)
  assert.match(output, /FAIL.* delete secret EXAMPLE_API_KEY_\w+ failed: Error: delete failed/)
})

test('secrets-env fails when it cannot delete its sandbox', () => {
  const { code, record, output } = runExample(example('secrets-env'), { sandboxDeleteThrows: 'delete failed' })
  assert.equal(code, 1, output)
  assert.match(output, /FAIL.* delete sandbox sbx-0 failed: Error: delete failed/)
  assert.equal(record.deletedSecrets.length, 1)
})

test('secrets-env leaves a secret it did not create', () => {
  const { code, record, output } = runExample(example('secrets-env'), { secretSetThrows: 'already exists' })
  assert.equal(code, 1, output)
  assert.deepEqual(record.deletedSecrets, [])
})

test('images builds an image, boots a sandbox from it and deletes both', () => {
  const { code, record, output } = runExample(example('images'))
  assert.equal(code, 0, output)
  assert.equal(record.builtDockerfiles.length, 1)
  assert.deepEqual(record.imageWaits, [{ wait: 'ready', timeoutSeconds: IMAGE_WAIT_SECONDS }])
  assert.deepEqual(record.deletedImages, ['img-0'])
  assertCleanedUp(record)
})

for (const [label, scenario, message] of [
  ['a failed build', { buildWaits: ['failed'] }, /image example-img-\w+ ended failed/],
  ['a build that never settles', { buildWaits: [] }, /image example-img-\w+ did not settle within 1200 s/],
  ['a sandbox that does not start', { sandboxStates: ['creating'] }, /sandbox sbx-0 did not start \(state=creating\)/],
] as const) {
  test(`images deletes the image it built after ${label}`, () => {
    // Given a build, wait or create that does not succeed.
    const { code, record, output } = runExample(example('images'), scenario)
    // Then the run fails for that reason, and the image it built and any sandbox are deleted.
    assert.equal(code, 1, output)
    assert.match(output, message)
    assert.deepEqual(record.deletedImages, ['img-0'])
    assert.deepEqual(record.commands, [])
    assertCleanedUp(record)
  })
}

test('images finds and deletes an image whose build reply was lost', () => {
  // Given a build the API accepted but whose reply never arrived.
  const { code, record, output } = runExample(example('images'), { buildReplyLost: true })
  // Then the run fails, and the image is found by its unique name and deleted.
  assert.equal(code, 1, output)
  assert.match(output, /connection reset reading the built image/)
  assert.deepEqual(record.deletedImages, ['img-0'])
  assert.deepEqual(record.sandboxes, [])
})

test('images retries the image delete while the API still holds the image', () => {
  // Given an image delete refused twice with 409 after the sandbox delete.
  const { code, record, output } = runExample(example('images'), { imageDeleteConflicts: 2 })
  // Then the run still succeeds and the image is deleted.
  assert.equal(code, 0, output)
  assert.deepEqual(record.deletedImages, ['img-0'])
  assertCleanedUp(record)
})

test('volumes_share round-trips through the volume', () => {
  // The fake keeps /data on a sandbox's own disk unless a volume is mounted
  // there, so the round trip passes only through the mounted volume; and a
  // running sandbox sees another's write only once it pulls the volume.
  const { code, record, output } = runExample('volumes_share.ts', { volumeData: true })
  assert.equal(code, 0, output)
  assert.deepEqual(record.mounts.map(({ mounts }) => mounts), record.sandboxes.map(() => [{ volumeId: record.createdVolumes[0], mountPath: '/data' }]))
  // B pulls once, for A's write, and A once, for B's; C, created after both
  // writes were saved, needs none.
  assert.deepEqual(record.volumePulls.map(({ sandboxId, volumeId }) => [sandboxId, volumeId]), [['sbx-1', record.createdVolumes[0]], ['sbx-0', record.createdVolumes[0]]])
  assert.equal(record.deletedVolumes.length, 1)
  assert.deepEqual(record.deletedVolumes, record.createdVolumes)
  assertCleanedUp(record)
})

test('volumes_share pulls again until the write arrives', () => {
  // While a write is still being saved, a pull answers 'unchanged': the
  // reader pulls again, each time with a new requestId.
  const { code, record, output } = runExample('volumes_share.ts', { volumeData: true, pullLag: 2 })
  assert.equal(code, 0, output)
  const requestIds = record.volumePulls.map(({ requestId }) => requestId)
  assert.equal(requestIds.length, 4)
  assert.equal(new Set(requestIds).size, 4)
})

test('volumes_share keeps the requestId only while a pull is pending', () => {
  // A pending pull is asked again with the same requestId; any other result
  // is followed by a new one (twin in test_examples.py).
  const { code, record, output } = runExample('volumes_share.ts', { volumeData: true, pullScript: ['pending', 'pending', 'unchanged', 'pending'] })
  assert.equal(code, 0, output)
  const ids = record.volumePulls.map(({ requestId }) => requestId)
  // B: pending, pending, unchanged on one id; pending, then pulled on the next.
  // A: pulled on a third.
  assert.equal(ids.length, 6, output)
  assert.ok(ids[0] === ids[1] && ids[1] === ids[2], ids.join(','))
  assert.equal(ids[3], ids[4])
  assert.equal(new Set([ids[0], ids[3], ids[5]]).size, 3)
})

test('volumes_share fails when the write never arrives', () => {
  // Every pull answers 'unchanged': each reader pulls, pausing between pulls,
  // until its short wait ends, and the run still cleans up.
  const { code, record, output } = runExample('volumes_share.ts', { volumeData: true, pullLag: 1_000_000 }, { EXAMPLE_SYNC_TIMEOUT_SECONDS: '0.3', EXAMPLE_POLL_SECONDS: '0.1' })
  assert.equal(code, 1, output)
  assert.match(output, /FAIL: B did not see A's data: ""/)
  assert.ok(record.volumePulls.length >= 2, output)
  assertCleanedUp(record)
  assert.deepEqual(record.deletedVolumes, record.createdVolumes)
})

test('the fake volumes follow the SDK', () => {
  // As the SDK: get() of an absent volume without create is NotFoundError, and
  // a deleted volume's files go with it, so a volume created again under the
  // same name starts empty (twin in test_examples.py).
  const { code, output } = runExample('typescript/test-support/volume-lifecycle.ts', { volumeData: true })
  assert.equal(code, 0, output)
  assert.match(output, /^get absent: NotFoundError$/m)
  assert.match(output, /^first: <missing>$/m)
  assert.match(output, /^earlier before pull: <missing>$/m)
  assert.match(output, /^pull: pulled$/m)
  assert.match(output, /^earlier after pull: written$/m)
  assert.match(output, /^pull again: unchanged$/m)
  assert.match(output, /^pull unattached: ConflictError$/m)
  assert.match(output, /^delete mounted: ConflictError$/m)
  assert.match(output, /^recreated: <missing>$/m)
})

test('the fake applies a mount\'s subpath and readOnly', () => {
  // The fake resolves a path below the mount's subpath, and refuses a write
  // through a read-only mount, as the sandbox does.
  const { code, record, output } = runExample('typescript/test-support/volume-mounts.ts', { volumeData: true })
  assert.equal(code, 0, output)
  assert.match(output, /^write a: exit=0 $/m)
  assert.match(output, /^read b: exit=0 <missing>$/m)
  assert.match(output, /^read a read-only: exit=0 from-a$/m)
  assert.match(output, /^write a read-only: exit=1 .*Read-only file system$/m)
  assert.deepEqual(record.mounts.map(({ mounts }) => mounts), [
    [{ volumeId: record.createdVolumes[0], mountPath: '/data', subpath: 'a' }],
    [{ volumeId: record.createdVolumes[0], mountPath: '/data', subpath: 'b' }],
    [{ volumeId: record.createdVolumes[0], mountPath: '/data', subpath: 'a', readOnly: true }],
  ])
})

test('volumes cleans up the volume acquired with create enabled', () => {
  // Given: no volumes exist in the fake project.
  // When: the example acquires a named volume and mounts it in three sandboxes.
  const { code, record, output } = runExample(example('volumes'))
  // Then: cleanup removes that volume and every created sandbox.
  assert.equal(code, 0, output)
  assert.equal(record.createdVolumes.length, 1)
  assert.deepEqual(record.deletedVolumes, record.createdVolumes)
  assertCleanedUp(record)
})

for (const name of ['EXAMPLE_SYNC_TIMEOUT_SECONDS', 'EXAMPLE_POLL_SECONDS']) {
  for (const value of ['soon', 'NaN', 'Infinity', '-1', '86401', '1e300', ' ', '0x10', '1_0']) {
    test(`volumes_share refuses ${name}=${value} before creating anything`, () => {
      const { code, record, output } = runExample('volumes_share.ts', { volumeData: true }, { [name]: value })
      assert.equal(code, 2, output)
      assert.match(output, new RegExp(`${name} must be a non-negative number of seconds`))
      assert.deepEqual(record.createdVolumes, [])
      assert.deepEqual(record.sandboxes, [])
    })
  }
}

test('volumes_share reports a failed read instead of a partial result', () => {
  const { code, record, output } = runExample('volumes_share.ts', {
    volumeData: true,
    overrides: [['then cat /data/message\\.txt; fi$', 1, 'Input/output error']],
  })
  assert.equal(code, 1, output)
  assert.match(output, /failed \(exit=1\): Input\/output error/)
  assert.equal(record.deletedVolumes.length, 1)
})

test('volumes_share reports a failed write at its source', () => {
  const { code, record, output } = runExample('volumes_share.ts', {
    overrides: [['> /data/message\\.txt', 1, 'read-only file system']],
  })
  assert.equal(code, 1, output)
  assert.match(output, /message\.txt.*failed \(exit=1\): read-only file system/)
  assertCleanedUp(record)
  assert.equal(record.deletedVolumes.length, 1)
})

const DESKTOP = { DAYTONA_DESKTOP_IMAGE: 'desktop-image' }
const DESKTOP_IMAGES: Scenario['images'] = [['desktop-image', 'ready']]

test('computer-use records the desktop, downloads a usable recording and deletes the sandbox', () => {
  // Given a desktop image and a recording that completes.
  const { code, record } = runExample(example('computer-use'), { images: DESKTOP_IMAGES }, DESKTOP)
  // Then the example stops the recording, downloads it and cleans up.
  assert.equal(code, 0)
  assert.deepEqual(record.recordingsStopped, ['rec-1'])
  assert.deepEqual(record.recordingDownloads, ['rec-1'])
  assertCleanedUp(record)
})

for (const status of ['failed', 'interrupted', 'a-status-from-a-later-release']) {
  test(`computer-use fails without downloading a recording that ended ${status}`, () => {
    // Given a stop that returns a recording with no usable file.
    const { code, record, output } = runExample(example('computer-use'), { images: DESKTOP_IMAGES, recordingStatus: status }, DESKTOP)
    // Then the example reports it, never downloads it, and still cleans up.
    assert.equal(code, 1)
    assert.match(output, new RegExp(`ended ${status}`))
    assert.deepEqual(record.recordingDownloads, [])
    assertCleanedUp(record)
  })
}

test('computer-use reports unavailable desktop automation and deletes the sandbox', () => {
  const { code, record, output } = runExample(example('computer-use'), { images: DESKTOP_IMAGES, computerUseUnavailable: true }, DESKTOP)
  assert.equal(code, 1)
  assert.match(output, /desktop automation is not available/)
  assert.deepEqual(record.recordingsStopped, [])
  assertCleanedUp(record)
})

test('computer-use skips the desktop and cleans up when create returns a non-started sandbox', () => {
  const { code, record } = runExample(example('computer-use'), { images: DESKTOP_IMAGES, sandboxStates: ['creating'] }, DESKTOP)
  assert.equal(code, 1)
  assert.equal(record.sandboxes.length, 1)
  assert.deepEqual(record.recordingsStopped, [])
  assertCleanedUp(record)
})

test('computer-use needs DAYTONA_DESKTOP_IMAGE and creates nothing without it', () => {
  const { code, record } = runExample(example('computer-use'), { images: DESKTOP_IMAGES }, { DAYTONA_DESKTOP_IMAGE: '' })
  assert.equal(code, 2)
  assert.deepEqual(record.sandboxes, [])
})

test('computer-use stops the recording and keeps the error when a desktop action fails', () => {
  const { code, record, output } = runExample(example('computer-use'), { images: DESKTOP_IMAGES, desktopActionFails: true }, DESKTOP)
  assert.equal(code, 1)
  assert.match(output, /the mouse move failed/)
  assert.deepEqual(record.recordingsStopped, ['rec-1'])
  assert.deepEqual(record.recordingDownloads, [])
  assert.equal(record.sandboxes.length, 1)
  assertCleanedUp(record)
})

test('computer-use keeps the action error when stopping the recording also fails', () => {
  const { code, record, output } = runExample(example('computer-use'), { images: DESKTOP_IMAGES, desktopActionFails: true, recordingStopFails: true }, DESKTOP)
  assert.equal(code, 1)
  assert.match(output, /could not stop recording rec-1: Error: stop lost its connection/)
  assert.match(output, /Error: Error: the mouse move failed/)
  assert.equal(record.sandboxes.length, 1)
  assertCleanedUp(record)
})

test('computer-use gives up on a desktop that never gets ready and deletes the sandbox', () => {
  const { code, record } = runExample(example('computer-use'), { images: DESKTOP_IMAGES, desktopNeverReady: true }, { ...DESKTOP, EXAMPLE_DESKTOP_WAIT_SECONDS: '0' })
  assert.equal(code, 1)
  assert.deepEqual(record.recordingsStopped, [])
  assert.equal(record.sandboxes.length, 1)
  assertCleanedUp(record)
})

for (const value of ['soon', 'NaN', 'Infinity', '-1', '86401', ' ', '0x10', '1_0']) {
  test(`computer-use refuses EXAMPLE_DESKTOP_WAIT_SECONDS=${value} before creating a sandbox`, () => {
    const { code, record, output } = runExample(example('computer-use'), { images: DESKTOP_IMAGES }, { ...DESKTOP, EXAMPLE_DESKTOP_WAIT_SECONDS: value })
    assert.equal(code, 2)
    assert.match(output, /EXAMPLE_DESKTOP_WAIT_SECONDS must be a non-negative number of seconds/)
    assert.deepEqual(record.sandboxes, [])
  })
}

test('ci-job arms delete on its job and the action deletes the sandbox', () => {
  // Twin in python/test_examples.py.
  const { code, record } = runExample(example('ci-job'))
  assert.equal(code, 0)
  assert.equal(record.commands.length, 1)
  assert.deepEqual(record.exitActions, [{ sandboxId: 'sbx-0', pid: 4001, action: 'delete' }])
  // The action deleted the sandbox; the example did not have to.
  assert.deepEqual(record.actionDeletedSandboxes, ['sbx-0'])
  assert.deepEqual(record.deletedSandboxes, [])
})

test('ci-job deletes the sandbox itself when its action does not fire', () => {
  const { code, record } = runExample(example('ci-job'), { exitActionNeverFires: true })
  assert.equal(code, 1)
  assert.equal(record.exitActions.length, 1)
  assert.deepEqual(record.actionDeletedSandboxes, [])
  assertCleanedUp(record)
})
