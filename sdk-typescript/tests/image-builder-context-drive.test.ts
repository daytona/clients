/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import path from 'node:path'
import { BadRequestError } from '../src/v2/errors/DaytonaError.js'
import { contextEntries, leavesRoot, type ContextHost } from '../src/v2/contextEntries.js'

it.each([
  ['C:\\ctx', 'D:\\outside\\list', true],
  ['C:\\ctx', '\\\\server\\share\\list', true],
  ['C:\\ctx', 'C:\\outside\\list', true],
  ['C:\\ctx', 'C:\\ctx\\..\\list', true],
  ['C:\\ctx', 'C:\\ctx\\lists\\ignore', false],
  ['C:\\ctx', 'c:\\CTX\\lists\\ignore', false],
])('Windows: %s holds %s → leaves %s', (root, target, leaves) => {
  expect(leavesRoot(path.win32, root, target)).toBe(leaves)
})

it.each([
  ['/ctx', '/outside/list', true],
  ['/ctx', '/ctx/..list', false],
  ['/ctx', '/ctx/lists/ignore', false],
])('POSIX: %s holds %s → leaves %s', (root, target, leaves) => {
  expect(leavesRoot(path.posix, root, target)).toBe(leaves)
})

// Windows path rules over a stub file system: the ignore file resolves to
// another drive, which must be refused before it is read.
describe('contextEntries on Windows', () => {
  const host = (realpaths: ReadonlyMap<string, string>, readFile: jest.Mock): ContextHost => {
    const stub = {
      constants: { R_OK: 4, X_OK: 1 },
      access: async (): Promise<void> => undefined,
      realpath: async (name: string): Promise<Buffer> => {
        const resolved = realpaths.get(name)
        if (resolved === undefined) throw Object.assign(new Error(`ENOENT: ${name}`), { code: 'ENOENT' })
        return Buffer.from(resolved)
      },
      stat: async () => ({ isFile: () => true }),
      readFile,
    }
    // SAFETY: contextEntries calls only these members before it refuses the
    // ignore file, and readFile is asserted never to be called.
    return { fs: stub as unknown as ContextHost['fs'], path: path.win32 }
  }

  it.each([
    ['.dockerignore', undefined],
    ['Dockerfile.dockerignore', 'Dockerfile'],
  ])('refuses %s resolved on another drive', async (ignore, dockerfile) => {
    const readFile = jest.fn(async () => '[outside-line\n')
    const realpaths = new Map([['C:\\ctx', 'C:\\ctx'], [`C:\\ctx\\${ignore}`, 'D:\\outside\\list']])
    if (dockerfile !== undefined) realpaths.set(`C:\\ctx\\${dockerfile}`, `C:\\ctx\\${dockerfile}`)
    const refused = contextEntries('C:\\ctx', dockerfile, host(realpaths, readFile))
    await expect(refused).rejects.toBeInstanceOf(BadRequestError)
    await expect(refused).rejects.toThrow(`build context file leaves its local source: ${JSON.stringify(`C:\\ctx\\${ignore}`)}`)
    expect(readFile).not.toHaveBeenCalled()
  })
})
