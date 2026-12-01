/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Python's `str.isspace()` set, exactly: JavaScript's `trim()` also strips
// U+FEFF and keeps U+001C-U+001F and U+0085, so a name made only of those
// would be blank in one SDK and not the other.
const SPACE = new Set([
  0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x85, 0xa0, 0x1680,
  0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200a,
  0x2028, 0x2029, 0x202f, 0x205f, 0x3000,
])

function isSpace(value: string, index: number): boolean {
  return SPACE.has(value.charCodeAt(index))
}

/** Python's `not value.strip()`. @internal */
export function isBlank(value: string): boolean {
  for (let index = 0; index < value.length; index++) if (!isSpace(value, index)) return false
  return true
}

/** Whether any character is in Python's whitespace set. @internal */
export function hasSpace(value: string): boolean {
  for (let index = 0; index < value.length; index++) if (isSpace(value, index)) return true
  return false
}

/** Python's `value.strip()`, in linear time. @internal */
export function strip(value: string): string {
  let start = 0
  let end = value.length
  while (start < end && isSpace(value, start)) start++
  while (end > start && isSpace(value, end - 1)) end--
  return value.slice(start, end)
}

/**
 * A `DAYTONA_*` environment value with Python's whitespace and U+FEFF (the
 * byte order mark an editor or a file read can leave in front of a value)
 * trimmed from both ends, the same set in every SDK; `''` for an unset one.
 * @internal
 */
export function ambientText(value: string | undefined): string {
  if (value === undefined) return ''
  let start = 0
  let end = value.length
  while (start < end && isAmbientTrim(value, start)) start++
  while (end > start && isAmbientTrim(value, end - 1)) end--
  return value.slice(start, end)
}

function isAmbientTrim(value: string, index: number): boolean {
  return isSpace(value, index) || value.charCodeAt(index) === 0xfeff
}

/** Whether `value` holds a UTF-16 surrogate without its pair (it has no UTF-8 form). @internal */
export function hasLoneSurrogate(value: string): boolean {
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
