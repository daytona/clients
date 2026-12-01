/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

/**
 * Runs under the fake SDK only (examples.test.ts): looks up an absent volume,
 * then writes to a volume, reads the write from a sandbox that was already
 * running (before and after a pull), deletes the volume, creates it again
 * under the same name and reads it back. Prints one line per step.
 */

import { ConflictError, ImageBuilder, NotFoundError, type Sandbox } from '@daytona/sdk/v2'

import { client, IMAGE } from '../_common'

async function main(): Promise<void> {
  const daytona = client()
  const absent = await daytona.volumes.get('absent').then(() => 'found', (error: unknown) => error instanceof NotFoundError ? 'NotFoundError' : String(error))
  console.log(`get absent: ${absent}`)
  const read = "if [ -e /data/message.txt ]; then cat /data/message.txt; else echo '<missing>'; fi"
  let box: Sandbox | undefined
  const writeThenRead = async (volumeId: string): Promise<string> => {
    box = await daytona.createFromBuild(ImageBuilder.fromRegistry(IMAGE), { volumes: [{ volumeId, mountPath: '/data' }] })
    const before = await box.process.run(read)
    // The write must land, through the command and the fs alike.
    const written = await box.process.run('echo written > /data/message.txt')
    if (written.exitCode !== 0) throw new Error(`write failed: ${written.output}`)
    const back = await box.fs.readText('/data/message.txt')
    if (back !== 'written\n') throw new Error(`read back ${JSON.stringify(back)}`)
    // Bytes a read returns are a copy: changing them changes no file.
    const bytes = await box.fs.readBytes('/data/message.txt')
    bytes[0] = 0x58
    const again = await box.fs.readText('/data/message.txt')
    if (again !== 'written\n') throw new Error(`a changed read buffer reached the file: ${JSON.stringify(again)}`)
    await box.fs.writeText('/data/note.txt', 'note')
    const listed = (await box.fs.list('/data')).items.map((entry) => entry.name).sort()
    if (listed.join(',') !== 'message.txt,note.txt') throw new Error(`listed ${listed.join(',')}`)
    // The sandbox's own disk lists from its root; relative paths are refused.
    await box.fs.writeText('notes.txt', 'n').then(
      () => { throw new Error('a relative path was accepted') },
      (error: unknown) => { if (!String(error).includes('absolute')) throw error },
    )
    await box.fs.writeText('/root.txt', 'r')
    const names = (await box.fs.list('/')).items.map((entry) => entry.name)
    if (names.join(',') !== 'root.txt') throw new Error(`listed /: ${names.join(',')}`)
    return before.output
  }
  const first = await daytona.volumes.create({ name: 'reused' })
  // A sandbox that was running before the write sees it only after a pull.
  const earlier = await daytona.createFromBuild(ImageBuilder.fromRegistry(IMAGE), { volumes: [{ volumeId: first.id, mountPath: '/data' }] })
  console.log(`first: ${await writeThenRead(first.id)}`)
  const readEarlier = async (): Promise<string> => (await earlier.process.run(read)).output
  console.log(`earlier before pull: ${await readEarlier()}`)
  console.log(`pull: ${(await earlier.volumes.pull(first.id, { requestId: 'r1' })).status}`)
  console.log(`earlier after pull: ${await readEarlier()}`)
  console.log(`pull again: ${(await earlier.volumes.pull(first.id, { requestId: 'r2' })).status}`)
  const unattached = await earlier.volumes.pull('vol-other', { requestId: 'r3' }).then(() => 'pulled', (error: unknown) => error instanceof ConflictError ? 'ConflictError' : String(error))
  console.log(`pull unattached: ${unattached}`)
  await earlier.delete()
  // A mounted volume cannot be deleted: delete its sandbox first, as the API requires.
  const inUse = await daytona.volumes.delete(first.id, { idOnly: true }).then(() => 'deleted', (error: unknown) => error instanceof ConflictError ? 'ConflictError' : String(error))
  console.log(`delete mounted: ${inUse}`)
  await box?.delete()
  await daytona.volumes.delete(first.id, { idOnly: true })
  const second = await daytona.volumes.create({ name: 'reused' })
  console.log(`recreated: ${await writeThenRead(second.id)}`)
  await box?.delete()
  await daytona.volumes.delete(second.id, { idOnly: true })
}

main().catch((error: unknown) => {
  console.error(error)
  process.exit(1)
})
