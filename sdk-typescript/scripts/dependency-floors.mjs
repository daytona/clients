#!/usr/bin/env node
/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

// Prints `name@version` for the lowest version every runtime and peer
// dependency range in package.json allows, one per line, so CI can install
// exactly those versions and run the suite against them.
//
// Only `^x.y.z`, `~x.y.z` and `>=x.y.z` (optionally with an upper bound after
// a space) are accepted: anything else fails, so a new range shape is a
// conscious change to this script and not a silently untested floor.
import { readFileSync } from 'node:fs'

const pkg = JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8'))
const FLOOR = /^(?:\^|~|>=\s*)(\d+\.\d+\.\d+)(?:\s+<\S+)?$/

const floors = []
for (const field of ['dependencies', 'peerDependencies']) {
  for (const [name, range] of Object.entries(pkg[field] ?? {})) {
    const match = FLOOR.exec(range)
    if (match === null) {
      console.error(`${field}.${name}: cannot read a floor from "${range}"`)
      process.exit(1)
    }
    floors.push(`${name}@${match[1]}`)
  }
}
console.log(floors.join('\n'))
