/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { inspect } from 'node:util'
import { HttpTransport } from '../src/v2/http'
import { InterpreterService } from '../src/v2/Interpreter'
import { INTERNAL } from '../src/v2/internal'
import { ProcessService } from '../src/v2/Process'
import { createSandbox } from './helpers/sandbox'

// `String(handle)`, `console.log(handle)` and `util.inspect(handle)` show the
// handle's identity, field for field what the Python SDK's `repr()` shows.

const SECRET = 'dtnv_handle_identity_secret'

function toolbox(): HttpTransport {
  return new HttpTransport('http://toolbox.invalid', SECRET)
}

function handles(): readonly (readonly [object, string])[] {
  const sandbox = createSandbox({ id: 'sbx-1', class: 'linux', status: 'running' }, undefined, undefined, undefined, undefined, {
    toolboxUrl: 'http://toolbox.invalid',
    accessToken: SECRET,
  })
  const process = new ProcessService(INTERNAL, toolbox(), 'sbx-1')
  return [
    [sandbox, "Sandbox(id='sbx-1', state='started')"],
    [process.connect({ sandboxId: 'sbx-1', processId: 'proc-1', kind: 'exec' }), "ProcessHandle(sandboxId='sbx-1', id='proc-1', kind='exec')"],
    [process.connect('proc-2'), "ProcessHandle(sandboxId='sbx-1', id='proc-2', kind=undefined)"],
    [process.connectSession('sess-1'), "Session(sandboxId='sbx-1', id='sess-1')"],
    [
      new InterpreterService(INTERNAL, toolbox(), 'sbx-1').connectContext('ctx-1', 'python'),
      "InterpreterContext(sandboxId='sbx-1', contextId='ctx-1', language='python')",
    ],
  ]
}

describe('handle identity text', () => {
  it.each(handles())('shows the identity of %s', (handle, identity) => {
    // When / Then
    expect(String(handle)).toBe(identity)
    expect(`${handle}`).toBe(identity)
    expect(inspect(handle)).toBe(identity)
    expect(inspect(handle, { depth: null, showHidden: true })).toBe(identity)
    expect(inspect({ handle }, { breakLength: Infinity })).toBe(`{ handle: ${identity} }`)
  })

  it('never shows a credential the handle holds', () => {
    for (const [handle] of handles()) {
      const shown = [String(handle), inspect(handle, { depth: null, showHidden: true }), inspect([handle], { depth: null, showHidden: true })]
      expect(shown.join('\n')).not.toContain(SECRET)
    }
  })

  it.each([
    ['a\nb', "'a\\nb'"],
    ["it's", `"it's"`],
    ['say "hi"', `'say "hi"'`],
    [`both ' "`, `'both \\' "'`],
    ['tab\there\\x', "'tab\\there\\\\x'"],
    ['del\x7f\x85\u2028\x00', "'del\\x7f\\x85\\u2028\\x00'"],
  ])('quotes %j as the Python repr() does, so it cannot split a log line', (id, quoted) => {
    // Given
    const process = new ProcessService(INTERNAL, toolbox(), 'sbx-1')
    // When
    const shown = String(process.connectSession(id))
    // Then
    expect(shown).toBe(`Session(sandboxId='sbx-1', id=${quoted})`)
    expect(shown).not.toMatch(/[\n\r\u2028]/)
  })

  it('follows the observed sandbox state', () => {
    // Given
    const sandbox = createSandbox('sbx-1')
    // Then
    expect(String(sandbox)).toBe("Sandbox(id='sbx-1', state='unknown')")
  })

  it('keeps the serialized form unchanged', () => {
    // Given
    const process = new ProcessService(INTERNAL, toolbox(), 'sbx-1')
    // Then
    expect(JSON.stringify(process.connect({ sandboxId: 'sbx-1', processId: 'proc-1', kind: 'exec' })))
      .toBe('{"sandboxId":"sbx-1","processId":"proc-1","kind":"exec"}')
    expect(JSON.stringify(process.connectSession('sess-1'))).toBe('{"sandboxId":"sbx-1","sessionId":"sess-1"}')
  })
})
