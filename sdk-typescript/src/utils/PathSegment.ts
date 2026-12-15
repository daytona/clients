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
  if (value.trim() === '') throw new DaytonaInvalidArgumentError(`${name} must be a non-empty string`)
  if (value === '.' || value === '..') throw new DaytonaInvalidArgumentError(`${name} must not be '.' or '..'`)
  if (hasLoneSurrogate(value)) throw new DaytonaInvalidArgumentError(`${name} must not contain a surrogate code point`)
  return encodeURIComponent(value).replace(/[!'()*]/g, (char) => `%${char.charCodeAt(0).toString(16).toUpperCase()}`)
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
