/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { Filter, Matcher, readPatterns, walkArchiveEntries } from './dockerignore.js'
import type { TarEntry } from './contextTar.js'
import { badRequest } from './options.js'
import { decodeContextPath, utf8ContextPath } from './contextPath.js'

/**
 * Whether `target` lies outside `root`. On Windows `relative()` returns an
 * absolute path when the two are on different drives or shares.
 * @internal
 */
export function leavesRoot(path: Pick<typeof import('node:path'), 'relative' | 'isAbsolute' | 'sep'>, root: string, target: string): boolean {
  const inside = path.relative(root, target)
  return inside === '..' || inside.startsWith(`..${path.sep}`) || path.isAbsolute(inside)
}

/** The file system and path rules a context is read with; tests pass another platform's. @internal */
export interface ContextHost {
  readonly fs: typeof import('node:fs/promises')
  readonly path: typeof import('node:path')
}

async function nodeHost(): Promise<ContextHost> {
  const fsSpecifier = 'node:fs/promises'
  const pathSpecifier = 'node:path'
  const fs: typeof import('node:fs/promises') = await import(/* @vite-ignore */ /* webpackIgnore: true */ fsSpecifier)
  const path: typeof import('node:path') = await import(/* @vite-ignore */ /* webpackIgnore: true */ pathSpecifier)
  return { fs, path }
}

/** Resolve Docker's ignore-file precedence and validate entries without following links. @internal */
export async function contextEntries(root: string, dockerfile?: string, host?: ContextHost): Promise<readonly TarEntry[]> {
  const { fs, path } = host ?? await nodeHost()
  const denied = (error: unknown): boolean => typeof error === 'object' && error !== null && 'code' in error && (error.code === 'EACCES' || error.code === 'EPERM')
  const given = path.resolve(utf8ContextPath(root))
  let absolute: string
  try {
    absolute = decodeContextPath(await fs.realpath(given, { encoding: 'buffer' }))
    // Listing is probed up front: an unreadable root is a typed refusal, as
    // an unreadable directory found by the walk is.
    await fs.access(absolute, fs.constants.R_OK | fs.constants.X_OK)
  } catch (error) {
    if (denied(error)) throw badRequest(`build context directory is not readable: ${JSON.stringify(given)}`)
    throw error
  }
  const realRoot = absolute
  const regularFile = async (relative: string): Promise<string> => {
    const filename = path.join(absolute, relative)
    try {
      await fs.access(filename, fs.constants.R_OK)
    } catch (error) {
      if (denied(error)) throw badRequest(`build context file is not readable: ${JSON.stringify(filename)}`)
      throw error
    }
    const resolved = decodeContextPath(await fs.realpath(filename, { encoding: 'buffer' }))
    if (leavesRoot(path, realRoot, resolved)) throw badRequest(`build context file leaves its local source: ${JSON.stringify(filename)}`)
    if (!(await fs.stat(filename)).isFile()) throw badRequest(`build context path is not a regular file: ${JSON.stringify(filename)}`)
    return filename
  }
  let dockerfileName: string | undefined
  if (dockerfile !== undefined) {
    if (dockerfile.includes('\0') || path.isAbsolute(dockerfile) || path.win32.isAbsolute(dockerfile)) throw badRequest('dockerfile must be a relative path inside the build context')
    // Lexical, as Python and the CLI check it: resolving against the real
    // root would let `../<root name>/Dockerfile` re-enter through its name.
    const lexical = path.posix.normalize(dockerfile.split(path.sep).join('/'))
    if (lexical === '.' || lexical === '..' || lexical.startsWith('../')) throw badRequest('dockerfile must be a relative path inside the build context')
    const resolvedDockerfile = path.resolve(absolute, dockerfile)
    const relative = path.relative(absolute, resolvedDockerfile)
    if (leavesRoot(path, absolute, resolvedDockerfile) || relative === '') throw badRequest('dockerfile must be a relative path inside the build context')
    dockerfileName = relative.split(path.sep).join('/')
    try { await regularFile(relative) }
    catch (error) {
      if (typeof error === 'object' && error !== null && 'code' in error && (error.code === 'ENOENT' || error.code === 'ENOTDIR' || error.code === 'ELOOP')) {
        throw badRequest(`dockerfile ${JSON.stringify(dockerfile)} does not exist in the build context`)
      }
      throw error
    }
  }
  // The ignore-file candidates, tried in order as the CLI and Python try them:
  // a missing (or dangling) one falls through to the next; a link loop is
  // refused like any other ignore file that is not a regular file.
  const candidates = dockerfileName === undefined ? ['.dockerignore'] : [dockerfileName + '.dockerignore', '.dockerignore']
  let selected = '.dockerignore'
  let patterns: readonly string[] = []
  for (const candidate of candidates) {
    try {
      patterns = readPatterns(await fs.readFile(await regularFile(candidate), 'utf8'))
      selected = candidate
      break
    } catch (error) {
      const code = typeof error === 'object' && error !== null && 'code' in error ? error.code : undefined
      if (code === 'ELOOP') throw badRequest(`build context path is not a regular file: ${JSON.stringify(path.join(absolute, candidate))}`)
      if (code !== 'ENOENT' && code !== 'ENOTDIR') throw error
    }
  }
  const always = dockerfileName === undefined ? [] : [dockerfileName, '.dockerignore', selected]
  const filter = new Filter(new Matcher(patterns), always)
  const entries: TarEntry[] = []
  await walkArchiveEntries(absolute, filter, async (entry) => {
    if (dockerfileName === undefined && entry.rel === '.dockerignore') return
    const base = { name: entry.rel, mode: entry.info.mode }
    if (entry.info.isFile()) entries.push({ ...base, kind: 'file', localPath: entry.current, size: entry.info.size, dev: entry.info.dev, ino: entry.info.ino })
    else if (entry.info.isDirectory()) entries.push({ ...base, kind: 'dir' })
    else if (entry.info.isSymbolicLink()) {
      // Read as bytes: a target that is not UTF-8 is refused, not replaced.
      const target = decodeContextPath(await fs.readlink(entry.current, { encoding: 'buffer' }))
      // Lexical, relative to the source (as Python): resolving against the
      // host path would let `../../<root name>/x` re-enter through the root's
      // own name, which differs between machines.
      const relative = path.posix.normalize(path.posix.join(path.posix.dirname(entry.rel), target))
      if (path.isAbsolute(target) || relative === '..' || relative.startsWith('../')) {
        throw badRequest(`symbolic link leaves its local source: ${JSON.stringify(entry.current)}`)
      }
      entries.push({ ...base, kind: 'symlink', target })
    } else throw badRequest(`unsupported file type in build context: ${JSON.stringify(entry.current)}`)
  })
  return entries
}
