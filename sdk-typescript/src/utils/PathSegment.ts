/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { DaytonaInvalidArgumentError } from '../errors/DaytonaError'

/**
 * Encodes an id for a hand-built toolbox URL as exactly one path segment.
 *
 * Every character outside the unreserved set is percent-encoded (`/`, `?` and
 * `#` included), so the id cannot add segments, a query or a fragment. An id
 * that is not a string, is empty or whitespace only, is `.` or `..` (URL
 * resolution would drop or collapse it) or holds an unpaired UTF-16 surrogate
 * (no UTF-8 form) is rejected before any request is made.
 *
 * @param value - The id to place in the path.
 * @param name - Name of the argument, used in the error message.
 * @throws {DaytonaInvalidArgumentError} If `value` cannot be one path segment.
 * @internal
 */
export function pathSegment(value: unknown, name: string): string {
  if (typeof value !== 'string') throw new DaytonaInvalidArgumentError(`${name} must be a string`)
  if (isBlank(value)) throw new DaytonaInvalidArgumentError(`${name} must be a non-empty string`)
  if (value === '.' || value === '..') throw new DaytonaInvalidArgumentError(`${name} must not be '.' or '..'`)
  if (hasLoneSurrogate(value)) throw new DaytonaInvalidArgumentError(`${name} must not contain a surrogate code point`)
  return encodeURIComponent(value).replace(/[!'()*]/g, (char) => `%${char.charCodeAt(0).toString(16).toUpperCase()}`)
}

// Python's `str.isspace()` set, the whitespace rule every Daytona SDK uses for
// blank ids (`trim()` differs: it strips U+FEFF and keeps U+001C-U+001F, U+0085).
const SPACE = new Set([
  0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x85, 0xa0, 0x1680, 0x2000, 0x2001, 0x2002, 0x2003,
  0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000,
])

function isBlank(value: string): boolean {
  for (let index = 0; index < value.length; index++) if (!SPACE.has(value.charCodeAt(index))) return false
  return true
}

function hasLoneSurrogate(value: string): boolean {
  for (let index = 0; index < value.length; index++) {
    const unit = value.charCodeAt(index)
    if (unit >= 0xd800 && unit <= 0xdbff) {
      const next = value.charCodeAt(index + 1)
      if (next >= 0xdc00 && next <= 0xdfff) {
        index++
        continue
      }
      return true
    }
    if (unit >= 0xdc00 && unit <= 0xdfff) return true
  }
  return false
}
