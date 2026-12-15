/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';
import { gpuTypeProblems } from './check-v2-surface.mjs';

const script = fileURLToPath(new URL('./check-v2-surface.mjs', import.meta.url));
const receivers = {
  ptyHandle: { py: { types: ['PtyHandle', 'AsyncPtyHandle'] }, ts: { types: ['PtyHandle'] }, producedBy: ['connect-pty'] },
};

function runMapping(suggestions, context, files, extra = {}) {
  const directory = mkdtempSync(join(tmpdir(), 'v2-surface-'));
  context.after(() => rmSync(directory, { recursive: true, force: true }));
  const path = join(directory, 'mapping.json');
  writeFileSync(path, JSON.stringify({ receivers, suggestions, ...extra }));
  let entryScript = script;
  if (files) {
    entryScript = join(directory, 'upgrade/scripts/check-v2-surface.mjs');
    mkdirSync(dirname(entryScript), { recursive: true });
    for (const name of ['check-v2-surface.mjs', 'optional-arguments.mjs', 'v2-typescript-surface.mjs', 'v2-python-surface.py']) {
      copyFileSync(new URL(name, import.meta.url), join(dirname(entryScript), name));
    }
    mkdirSync(join(directory, 'sdk-typescript'), { recursive: true });
    symlinkSync(fileURLToPath(new URL('../../sdk-typescript/node_modules', import.meta.url)), join(directory, 'sdk-typescript/node_modules'));
    writeFileSync(join(directory, 'sdk-typescript/tsconfig.json'), JSON.stringify({ compilerOptions: {
      strict: true, target: 'ES2022', module: 'ESNext', moduleResolution: 'Bundler', skipLibCheck: true,
    } }));
    for (const [name, text] of Object.entries(files)) {
      mkdirSync(dirname(join(directory, name)), { recursive: true });
      writeFileSync(join(directory, name), text);
    }
  }
  return spawnSync(process.execPath, [entryScript, '--mapping', path], { encoding: 'utf8' });
}

test('binds every current form when checked through the CLI', () => {
  // Given: the real mapping and in-repo SDK sources.
  // When: the same command used by CI runs.
  const result = spawnSync(process.execPath, [script], { encoding: 'utf8' });
  // Then: all non-null forms bind successfully.
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /^v2 surface bound: \d+ py forms, \d+ ts forms(, \d+ direct rewrites)?\n$/);
});

test('binds typed handles when forms contain local declarations and opaque user data', (context) => {
  // Given: free receivers, inferred locals, user inputs, callbacks and prose.
  const suggestions = [
    { id: 'user-data', v2: {
      py: '{sandbox}.git.get_config(f"remote.{name}.url", path=user_path)',
      ts: 'const handle = await {sandbox}.pty.start(undefined, { terminal: { cols, rows } }); await handle.attach()',
    } },
    { id: 'fork', v2: {
      py: '{client}.v2.get(id).fork(name=name, memory=False)',
      ts: '{client}.v2.get(id).then(source => source.fork({ name, memory: false }))',
    } },
    { id: 'connect-pty', v2: { py: '{sandbox}.pty.connect(pty_id)', ts: '{sandbox}.pty.connect(ptyId)' } },
    { id: 'handle', receiver: 'ptyHandle', v2: { py: 'handle.wait()', ts: 'handle.wait()' } },
    { id: 'connection', receiver: 'ptyHandle', v2: { py: 'connection.close()', ts: 'connection.close()' } },
    { id: 'notes-only', v2: { py: null, ts: null }, notes: { py: ['set_lifecycle'], ts: ['sizeGb'] } },
  ];
  // When: checking expression forms, not prose or user argument types.
  const result = runMapping(suggestions, context);
  // Then: the typed chains bind without spurious user-data diagnostics.
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout, 'v2 surface bound: 5 py forms, 5 ts forms\n');
});

test('rejects missing service chains when unrelated SDK methods still exist', (context) => {
  // Given: four methods on a service absent from the SDK.
  const suggestions = ['create', 'delete', 'get', 'list'].map((method) => ({
    id: `client.missingService.${method}`, receiver: 'client',
    v2: { py: `{client}.v2.missing_service.${method}(name)`, ts: `{client}.v2.missingService.${method}(name)` },
  }));
  // When: resolving the full receiver chain in both SDKs.
  const result = runMapping(suggestions, context);
  // Then: every row fails in both languages at the missing service member.
  assert.equal(result.status, 1, result.stderr);
  for (const entry of suggestions) for (const lang of ['py', 'ts']) {
    assert.ok(result.stderr.split('\n').some((line) => line.startsWith(`${entry.id} ${lang} `) && line.includes(lang === 'py' ? 'missing_service' : 'missingService')), result.stderr);
  }
});

test('rejects stale methods, parameters and overloads when the SDK has renamed them', (context) => {
  // Given: invalid surface spanning signature, syntax and receiver failures.
  const cases = [
    ['lifecycle-name', 'sandbox', '{sandbox}.set_lifecycle(idle_timeout_secs=interval)', '{sandbox}.setLifecycle({ idleTimeoutSecs: interval })'],
    ['lifecycle-key', 'sandbox', '{sandbox}.update_lifecycle_policy(timeout_secs=ttl)', "{sandbox}.updateLifecyclePolicy({ 'timeoutSecs': ttl })"],
    ['unknown-option', 'client', '{client}.v2.create(unknown_option=True)', '{client}.v2.create({ unknownOption: true })'],
    ['handle-method', 'ptyHandle', 'handle.to_dict()', "handle['missingV2Call']()"],
    ['connection-method', 'ptyHandle', 'connection.send_input(data)', 'connection.sendInput(data)'],
    ['unknown-receiver', undefined, 'mystery.run()', 'mystery.run()'],
    ['syntax', 'sandbox', '{sandbox}.pause(', '{sandbox}.pause('],
    ['wrong-overload', 'sandbox', null, '{sandbox}.stop(1, 2, 3)'],
    ['duplicate-keyword', 'sandbox', '{sandbox}.git.get_config(key, path=first, path=second)', null],
  ];
  const suggestions = cases.map(([id, receiver, py, ts]) => ({ id, receiver, v2: { py, ts } }));
  // When: one compiler program and Python AST index check the batch.
  const result = runMapping(suggestions, context);
  // Then: every invalid form is attributed to its row, language and source.
  assert.equal(result.status, 1, result.stderr);
  for (const entry of suggestions) for (const lang of ['py', 'ts']) {
    if (entry.v2[lang] === null) continue;
    assert.ok(result.stderr.split('\n').some((line) => line.startsWith(`${entry.id} ${lang} `)
      && line.endsWith(` | ${entry.v2[lang]}`)), result.stderr);
  }
});

const fixtureSdk = {
  'sdk-python/src/daytona/_client.py': `from .v2.daytona import AsyncDaytona as DaytonaV2Client
class Daytona:
    @property
    def v2(self) -> DaytonaV2Client:
        return DaytonaV2Client()
`,
  'sdk-python/src/daytona/v2/daytona.py': `class AsyncDaytona:
    async def create(self, *, region=None,
                     # commented_option=False,
                     ):
        pass
class Unrelated:
    async def create(self, *, commented_option=False):
        pass
`,
  'sdk-typescript/src/index.ts': `import { Client } from './v2/index.js';
export class Daytona { get v2(): Client { return new Client(); } }`,
  'sdk-typescript/src/v2/index.ts': `export class Client { create(options: { region?: string;
// commentedOption?: boolean;
}) {} }
export class Unrelated { create(options: { commentedOption?: boolean }) {} }
export class Sandbox {}`,
};

test('rejects commented-out parameters when another class still accepts the same name', (context) => {
  // Given: a synthetic SDK whose signature excludes a commented-out option.
  const entry = { id: 'commented', v2: {
    py: '{client}.v2.create(commented_option=True)', ts: '{client}.v2.create({ commentedOption: true })',
  } };
  // When: resolving the root property to the actual method declaration.
  const result = runMapping([entry], context, fixtureSdk);
  // Then: unrelated methods cannot bless a commented-out parameter.
  assert.equal(result.status, 1, result.stderr);
  for (const lang of ['py', 'ts']) assert.match(result.stderr, new RegExp(`commented ${lang} .*${lang === 'py' ? 'commented_option' : 'commentedOption'}`));
});

test('accepts visible parameters when they belong to the resolved class', (context) => {
  // Given: the same fixture with a valid option and arbitrary user value.
  const entry = { id: 'visible', v2: {
    py: '{client}.v2.create(region=region)', ts: '{client}.v2.create({ region })',
  } };
  // When: binding that signature through the root property.
  const result = runMapping([entry], context, fixtureSdk);
  // Then: both forms bind through their concrete receiver.
  assert.equal(result.status, 0, result.stderr);
  assert.equal(result.stdout, 'v2 surface bound: 1 py forms, 1 ts forms\n');
});

const mapping = JSON.parse(readFileSync(new URL('../mapping/mapping.json', import.meta.url), 'utf8'));
const sendInput = mapping.suggestions.find((entry) => entry.id === 'ptyHandle.sendInput');
// The rows that produce a PTY handle, which the form check binds `handle` through.
const producers = mapping.suggestions.filter((entry) => mapping.receivers.ptyHandle.producedBy.includes(entry.id));
const shipped = { receivers: mapping.receivers };

test('accepts the shipped direct rewrites and v2 receivers', (context) => {
  // Given: the shipped direct row and v2 receiver table.
  // When: the checker binds them.
  const result = runMapping([...producers, sendInput], context, undefined, { ...shipped, v2Receivers: mapping.v2Receivers });
  // Then
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /1 direct rewrites/);
});

test('rejects direct rewrites and v2 receivers the SDK does not have', (context) => {
  // Given: each kind of broken rewrite or receiver.
  const v2Receivers = structuredClone(mapping.v2Receivers);
  v2Receivers.processHandle.py.types.push('NoSuchService');
  v2Receivers.processHandle.ts.types.push('NoSuchService');
  const rows = [
    { ...sendInput, id: 'renamed', v2: { py: 'handle.write_stdinx(data)', ts: 'handle.writeStdinx(data)' },
      rewrite: { ...sendInput.rewrite, py: '{receiver}.write_stdinx({0})', ts: '{receiver}.writeStdinx({0})' } },
    { ...sendInput, id: 'hardcoded', rewrite: { ...sendInput.rewrite, py: "{receiver}.write_stdin('')", ts: "{receiver}.writeStdin('')" } },
    { ...sendInput, id: 'transformed', rewrite: { ...sendInput.rewrite, py: '{receiver}.write_stdin(str({0}))', ts: '{receiver}.writeStdin(String({0}))' } },
    { ...sendInput, id: 'nested-form', v2: { py: 'wrap(handle.write_stdin(data))', ts: 'wrap(handle.writeStdin(data))' } },
    { ...sendInput, id: 'mismatch', rewrite: { ...sendInput.rewrite, py: '{receiver}.close_stdin({0})', ts: '{receiver}.closeStdin({0})' } },
    { ...sendInput, id: 'arity', rewrite: { ...sendInput.rewrite, py: '{receiver}.write_stdin()', ts: '{receiver}.writeStdin({0}, {1}, {2})' } },
    { ...sendInput, id: 'order', rewrite: { ...sendInput.rewrite, py: '{receiver}.write_stdin({1})', ts: '{receiver}.writeStdin({1})' } },
    { ...sendInput, id: 'unclosed', rewrite: { ...sendInput.rewrite, py: '{receiver}.write_stdin({0}, {1)', ts: '{receiver}.writeStdin({0}, {1)' } },
    { ...sendInput, id: 'unknown-receiver', rewrite: { ...sendInput.rewrite, receiver: 'nowhere' } },
    { ...sendInput, id: 'v2-name', v0: { py: 'resize', ts: 'resize' } },
    { ...sendInput, id: 'not-direct', category: 'differs' },
  ];
  // When
  const result = runMapping([...producers, ...rows], context, undefined, { ...shipped, v2Receivers });
  // Then: every problem is reported against its row or receiver.
  assert.equal(result.status, 1, result.stdout);
  for (const expected of [
    /v2Receivers\.processHandle py daytona\.v2 does not export NoSuchService/,
    /v2Receivers\.processHandle ts TS\d+: .*NoSuchService/,
    /renamed \(rewrite\) py .*write_stdinx/,
    /renamed \(rewrite\) ts TS\d+: .*writeStdinx/,
    /hardcoded \(rewrite\) py: expected \{receiver\}\.method\(\{0\}, \{1\}, \.\.\.\) with each argument passed through/,
    /hardcoded \(rewrite\) ts: expected \{receiver\}\.method\(\{0\}, \{1\}, \.\.\.\) with each argument passed through/,
    /transformed \(rewrite\) py: expected \{receiver\}\.method/,
    /transformed \(rewrite\) ts: expected \{receiver\}\.method/,
    /nested-form \(rewrite\) py: is not the v2 form's call wrap/,
    /nested-form \(rewrite\) ts: is not the v2 form's call wrap/,
    /mismatch \(rewrite\) py: is not the v2 form's call handle\.write_stdin\(data\)/,
    /mismatch \(rewrite\) ts: is not the v2 form's call handle\.writeStdin\(data\)/,
    /arity \(rewrite\) py: is not the v2 form's call handle\.write_stdin\(data\) with the same arguments/,
    /arity \(rewrite\) ts: is not the v2 form's call handle\.writeStdin\(data\) with the same arguments/,
    /order \(rewrite\) py: expected \{receiver\} then/,
    /order \(rewrite\) ts: expected \{receiver\} then/,
    /unclosed \(rewrite\) py: expected \{receiver\} then/,
    /unclosed \(rewrite\) ts: expected \{receiver\} then/,
    /unknown-receiver \(rewrite\) py: unknown v2 receiver nowhere/,
    /unknown-receiver \(rewrite\) ts: v2Receivers\.nowhere names no TypeScript class/,
    /v2-name \(rewrite\) py .*has a member resize/,
    /v2-name \(rewrite\) ts TS2578/,
    /not-direct \(rewrite\) py: only a direct row has a rewrite/,
    /not-direct \(rewrite\) ts: only a direct row has a rewrite/,
  ]) assert.match(result.stderr, expected);
  // Only the broken parts are reported: the producers and the forms bind.
  assert.doesNotMatch(result.stderr, /unresolved receiver/);
});

test('rejects a v2 receiver that names no Python class', (context) => {
  // Given: a direct row whose v2 receiver lists no Python type.
  const v2Receivers = structuredClone(mapping.v2Receivers);
  v2Receivers.processHandle.py.types = [];
  // When
  const result = runMapping([...producers, sendInput], context, undefined, { ...shipped, v2Receivers });
  // Then
  assert.equal(result.status, 1, result.stdout);
  assert.match(result.stderr, /v2Receivers\.processHandle py: no class/);
  assert.match(result.stderr, /ptyHandle\.sendInput \(rewrite\) py: unknown v2 receiver processHandle/);
});

test('rejects an unused v2 receiver with an empty type list in either language', (context) => {
  // Given: entries no direct row uses, one with no TypeScript and one with no Python class.
  const v2Receivers = { ...structuredClone(mapping.v2Receivers),
    noTs: { py: { types: ['ProcessHandle'] }, ts: { types: [] } },
    noPy: { py: { types: [] }, ts: { types: ['ProcessHandle'] } } };
  // When
  const result = runMapping([...producers, sendInput], context, undefined, { ...shipped, v2Receivers });
  // Then
  assert.equal(result.status, 1, result.stdout);
  assert.match(result.stderr, /v2Receivers\.noTs ts: no class/);
  assert.match(result.stderr, /v2Receivers\.noPy py: no class/);
});

test('holds the mapping\'s v2 GPU types to both SDKs\' GpuType', () => {
  // Given: the SDK checkout and the shipped mapping.
  const root = fileURLToPath(new URL('../../', import.meta.url));
  // Then: the shipped types match, and an extra or a renamed one is reported for both SDKs.
  assert.deepEqual(gpuTypeProblems(mapping, root), []);
  const extra = structuredClone(mapping);
  extra.gpu.v2Types.B200 = 'b200';
  const problems = gpuTypeProblems(extra, root);
  assert.equal(problems.length, 2, problems.join('\n'));
  assert.match(problems[0], /Python GpuType/);
  assert.match(problems[1], /TypeScript GpuType/);
  const renamed = structuredClone(mapping);
  renamed.gpu.v2Types = Object.fromEntries(Object.entries(mapping.gpu.v2Types).map(([name, value]) => [name, value.toUpperCase()]));
  assert.equal(gpuTypeProblems(renamed, root).length, 2);
});

test('compares the v2 GPU types as a set, and reports a missing or widened GpuType', (context) => {
  // Given: SDK sources whose GpuType lists the shipped types in another order.
  const root = mkdtempSync(join(tmpdir(), 'v2-gpu-types-'));
  context.after(() => rmSync(root, { recursive: true, force: true }));
  const put = (name, text) => {
    mkdirSync(dirname(join(root, name)), { recursive: true });
    writeFileSync(join(root, name), text);
  };
  const types = Object.entries(mapping.gpu.v2Types).reverse();
  const python = `class GpuType(str, Enum):\n    """GPU types."""\n\n${types.map(([name, value]) => `    ${name} = "${value}"\n`).join('')}`;
  const typescript = `export type GpuType = ${types.map(([, value]) => `'${value}'`).join(' | ')}\n`;
  put('sdk-python/src/daytona/v2/types.py', python);
  put('sdk-typescript/src/v2/types.ts', typescript);
  // Then: the order does not matter, and a class that is the last block of its file is read.
  assert.deepEqual(gpuTypeProblems(mapping, root), []);
  // And: a union written over several lines, with a leading bar, is read too.
  put('sdk-typescript/src/v2/types.ts', `export type GpuType =\n${types.map(([, value]) => `  | '${value}'\n`).join('')}\nexport type Other = string\n`);
  assert.deepEqual(gpuTypeProblems(mapping, root), []);
  // And: a TypeScript alias with an arm that is not a string literal is reported.
  put('sdk-typescript/src/v2/types.ts', `${typescript.trimEnd()} | number\n`);
  assert.deepEqual(gpuTypeProblems(mapping, root), [`gpu.v2Types: the TypeScript GpuType is not a union of string literals: ${typescript.trim().replace('export type GpuType = ', '')} | number`]);
  // And: a Python GpuType with an extra member, a lowercase one included, is reported.
  put('sdk-typescript/src/v2/types.ts', typescript);
  put('sdk-python/src/daytona/v2/types.py', `${python}    b200 = "b200"\n`);
  assert.deepEqual(gpuTypeProblems(mapping, root), [
    `gpu.v2Types: ${JSON.stringify(Object.fromEntries(Object.entries(mapping.gpu.v2Types).sort(([left], [right]) => left.localeCompare(right))))} is not the Python GpuType ${JSON.stringify(Object.fromEntries([...Object.entries(mapping.gpu.v2Types), ['b200', 'b200']].sort(([left], [right]) => left.localeCompare(right))))}`,
  ]);
  // And: a Python member that is not a string literal is reported, as a widened TypeScript alias is.
  put('sdk-python/src/daytona/v2/types.py', `${python}    OTHER = object()\n`);
  assert.deepEqual(gpuTypeProblems(mapping, root), ['gpu.v2Types: the Python GpuType has members that are not string literals: OTHER = object()']);
  put('sdk-python/src/daytona/v2/types.py', python);
  // And: a missing class or alias is named as missing.
  put('sdk-python/src/daytona/v2/types.py', 'class Other(str, Enum):\n    A = "a"\n');
  put('sdk-typescript/src/v2/types.ts', 'export type Other = string\n');
  assert.deepEqual(gpuTypeProblems(mapping, root), [
    'gpu.v2Types: no GpuType class in sdk-python/src/daytona/v2/types.py',
    'gpu.v2Types: no GpuType alias in sdk-typescript/src/v2/types.ts',
  ]);
});
