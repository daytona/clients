// Copyright Daytona Platforms Inc.
// SPDX-License-Identifier: Apache-2.0

const assert = require('node:assert/strict')
const { test } = require('node:test')
const { redact } = require('./redact.js')
const { render } = require('./report.js')
const SHA = 'c8114371cbfae6ee7ffce6aea618f8de7f161c91'

test('redact: Daytona credentials never reach the comment', () => {
  const key = `dtn_${'a1'.repeat(16)}`
  const invite = `dtni_${'A'.repeat(43)}`
  assert.equal(redact(`DAYTONA_API_KEY=${key} and ${invite}.`), 'DAYTONA_API_KEY=REDACTED and REDACTED.')
  assert.equal(redact('dtn_short and plain text'), 'dtn_short and plain text')
  const encoded = JSON.stringify({ n: `printed:\n${key}`, t: `\t${key}_x` })
  assert.ok(!redact(encoded).includes(key))
  assert.ok(!redact(JSON.stringify(encoded)).includes(key))
  const hex = key.slice(4)
  const forms = [
    `\\u0064tn_${hex}`,
    `\\\\u0064\\\\u0074n\\\\u005f${hex}`,
    `%64%74%6e%5f${hex}`,
    `dtn&lowbar;${hex}`,
    `dtn&#95;${hex}`,
    `&#x64;tn_${hex}`,
    `dtn\\_${hex}`,
    `dtn_${hex.slice(0, 10)}\u200b${hex.slice(10)}`,
  ]
  for (const form of forms) {
    assert.equal(redact(`before ${form} after`), 'before REDACTED after', form)
    assert.ok(!redact(JSON.stringify({ t: form })).includes(hex.slice(0, 16)), `json ${form}`)
  }
  const json = JSON.stringify({ a: `x \\u0064tn_${hex} y`, b: 'z' })
  assert.deepEqual(JSON.parse(redact(json)), { a: 'x REDACTED y', b: 'z' })
  assert.equal(redact('100% of %20 and \\u0041 stay'), '100% of %20 and \\u0041 stay')
  for (const prefix of ['%a', '%6', '\\uabc', '"%2']) {
    const out = redact(`x${prefix}${key}`)
    assert.ok(out.startsWith('x') && out.endsWith('REDACTED') && !out.includes(hex.slice(0, 8)), prefix)
  }
  assert.ok(!redact(`x%a${invite}`).includes('A'.repeat(20)))
  for (const odd of ['boom \u001dtn_', '\ud83dtn_']) assert.deepEqual(JSON.parse(redact(JSON.stringify({ a: `${odd}${hex}` }))), { a: odd.startsWith('boom') ? 'boom REDACTED' : 'REDACTED' })
  for (const split of ['\u{e0020}', '\u{e0100}', '\\u200b', '&#8203;', '%E2%80%8B']) assert.equal(redact(`dtn${split}_${hex}`), 'REDACTED', split)
  for (const nested of [`%5Cu0064tn_${hex}`, `\\u0025\\u0036\\u0034tn_${hex}`, `${'\\'.repeat(20)}u0064tn_${hex}`, `&#x25;64tn_${hex}`]) {
    assert.ok(!redact(`a ${nested} b`).includes(hex.slice(0, 16)), nested)
  }
  for (const form of [`dtn&amp;lowbar;${hex}`, `&amp;#100;tn_${hex}`, `%FF%64%74%6E%E2%80%8B%5F${hex}`, `${'%41'.repeat(4095)}%E2%80%8B%64%74%6E%E2%80%8B%5F${hex}`]) {
    assert.ok(!redact(form).includes(hex.slice(0, 16)), form.slice(-50))
  }
  assert.equal(redact(`%EF%BB%BF dtn_${hex}`), '%EF%BB%BF REDACTED')
  const nest = (n) => { let t = `dtn_${hex}`; for (let i = 0; i < n; i += 1) t = t.replace(/[%_]/g, (c) => `%${c.charCodeAt(0).toString(16).toUpperCase()}`); return t }
  assert.ok(!redact(`a ${nest(10)} b`).includes(hex.slice(0, 16)))
  assert.equal(redact(`a ${nest(20)} b`), 'REDACTED (text too deeply encoded to check)')
  assert.equal(redact(`q=%E4%B8%AD%20%64tn_${hex}%20%E4%B8%AD&x=1`), 'q=%E4%B8%AD%20REDACTED%20%E4%B8%AD&x=1')
  const keys = `dtn_${hex} `.repeat(20000)
  assert.equal(redact(keys), 'REDACTED '.repeat(20000))
  assert.equal(redact('\\'.repeat(100000)), '\\'.repeat(100000))
  for (const mark of ['\u2061', '\u180e', '\u0301']) assert.equal(redact(`${key.slice(0, 9)}${mark}${key.slice(9)}`), 'REDACTED', escape(mark))
  for (const ref of ['&#x110000;', '&#1114112;', '&#xFFFFFF;', '&#9999999;']) assert.equal(redact(`a ${ref} b`), `a ${ref} b`)
  const out = render({ sha: SHA, runUrl: 'u', results: [{ title: 'Cli', finalStatus: 'failed', failureReason: `env shows ${key}` }] }).join('\n')
  assert.ok(!out.includes(key) && out.includes('env shows REDACTED'))
})
