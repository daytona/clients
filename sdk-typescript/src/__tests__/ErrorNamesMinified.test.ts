/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { createRequire } from 'node:module'
import { join } from 'node:path'
import { buildSync } from 'esbuild'
import * as errors from '../errors/DaytonaError'
import * as sdk from '../index'

type ErrorClass = new (message: string) => Error
type Exports = Record<string, unknown>

const packageRoot = join(__dirname, '..', '..')

/** The error module bundled and minified as an application build would, then loaded. */
function minifiedBundle(): { readonly exports: Exports; readonly code: string } {
  const result = buildSync({
    entryPoints: [join(packageRoot, 'src', 'errors', 'DaytonaError.ts')],
    bundle: true,
    minify: true,
    platform: 'node',
    format: 'cjs',
    packages: 'external',
    write: false,
    logLevel: 'silent',
  })
  const code = result.outputFiles[0]?.text ?? ''
  const module = { exports: {} as Exports }
  const load = new Function('require', 'module', 'exports', code) as (
    require: NodeRequire,
    module: { exports: Exports },
    exports: Exports,
  ) => void
  load(createRequire(join(packageRoot, 'package.json')), module, module.exports)
  return { exports: module.exports, code }
}

function errorClasses(namespace: Exports): ReadonlyArray<readonly [string, ErrorClass]> {
  return Object.entries(namespace).filter(
    (entry): entry is [string, ErrorClass] => typeof entry[1] === 'function' && entry[1].prototype instanceof Error,
  )
}

describe('error names in a minified bundle', () => {
  const { exports, code } = minifiedBundle()

  it('is actually minified', () => {
    expect(code).not.toMatch(/class DaytonaNotFoundError\b/)
  })

  it('keeps every exported error class name', () => {
    const classes = errorClasses(exports)
    expect(classes.map(([name]) => name).sort()).toEqual(
      errorClasses(errors)
        .map(([name]) => name)
        .sort(),
    )
    expect(classes.length).toBe(41)
    for (const [name, errorClass] of classes) {
      expect([name, errorClass.name]).toEqual([name, name])
      expect([name, new errorClass('boom').name]).toEqual([name, name])
    }
  })

  it('names instances by their class, with instanceof and user subclasses intact', () => {
    const DaytonaError = exports.DaytonaError as typeof errors.DaytonaError
    const DaytonaNotFoundError = exports.DaytonaNotFoundError as typeof errors.DaytonaNotFoundError
    const DaytonaTimeoutError = exports.DaytonaTimeoutError as typeof errors.DaytonaTimeoutError
    const DaytonaConnectionTimeoutError =
      exports.DaytonaConnectionTimeoutError as typeof errors.DaytonaConnectionTimeoutError

    const notFound = new DaytonaNotFoundError('missing', 404)
    expect(String(notFound)).toBe('DaytonaNotFoundError: missing')
    expect(notFound.stack?.split('\n')[0]).toBe('DaytonaNotFoundError: missing')
    expect(notFound).toBeInstanceOf(DaytonaError)
    expect(new DaytonaConnectionTimeoutError('slow')).toBeInstanceOf(DaytonaTimeoutError)

    class AppNotFoundError extends DaytonaNotFoundError {}
    const mine = new AppNotFoundError('mine')
    expect(mine.name).toBe('AppNotFoundError')
    expect(mine).toBeInstanceOf(DaytonaNotFoundError)
  })

  it('matches the unbundled names of every class the package exports', () => {
    const exported = errorClasses(sdk)
    expect(exported.length).toBe(41)
    for (const [name, errorClass] of exported) expect([name, errorClass.name]).toEqual([name, name])
  })
})
