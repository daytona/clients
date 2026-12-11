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

for (const [language, declaration] of [
  ['py', '    async def _experimental_unmapped(self):\n        pass\n'],
  ['ts', '  _experimental_unmapped() {}\n'],
  ['ts', '  public _experimental_unmapped() {}\n'],
  ['ts', '  public _experimental_unmapped = async () => {};\n'],
  ['ts', '  _experimental_unmapped = () => {};\n'],
  ['ts', '  public readonly _experimental_unmapped: () => Promise<void> = async () => {};\n'],
  ['ts', '  public _experimental_unmapped = function () {};\n'],
  ['ts', '  public _experimental_unmapped: () => void;\n'],
  ['ts', '  public _experimental_unmapped: { (): void };\n'],
  ['ts', '  public _experimental_unmapped?: (value: string) => void;\n'],
  ['ts', '  public _experimental_unmapped =\n    async () => {};\n'],
  ['ts', '  public _experimental_unmapped = (() => {});\n'],
  ['ts', '  public _experimental_unmapped: (() => void);\n'],
  ['ts', '  public _experimental_unmapped = () => {};\n  private _privateField = () => {};\n  protected _privateProtected: () => void;\n'],
]) {
  test(`reports uncovered ${language} experimental methods when declared as ${declaration.trim()}`, (context) => {
    // Given: mapped classes plus one experimental method and an ordinary private helper.
    // When: the CLI checks the fixture against the unchanged mapping.
    const result = checkFixture(context, language, declaration);
    // Then: the experimental method requires a row, but private helpers stay excluded.
    assert.equal(result.status, 1);
    assert.ok(result.stderr.includes(`client._experimental_unmapped (${language}): expected one suggestion, found 0`), result.stderr);
    assert.doesNotMatch(result.stderr, /_private/);
    assert.doesNotMatch(result.stderr, /v0Version/);
  });
}

test('reports a v0Version that is not the pinned release', (context) => {
  // Given: a fully covered fixture whose mapping names another 0.x release.
  // When: the CLI checks it.
  const result = checkFixture(context, 'py', '', (mapping) => { mapping.v0Version = '0.1.0'; });
  // Then: only the stale pin is reported.
  const pinned = readFileSync(new URL('../../scripts/v0-sdk-version', import.meta.url), 'utf8').split('\n')[0].trim().replace(/^v/, '');
  assert.equal(result.status, 1);
  assert.equal(result.stderr.trim(), `v0Version: 0.1.0 is not the pinned ${pinned} (scripts/v0-sdk-version)`);
});

test('reports v0 GPU types that are not the pinned GpuType', (context) => {
  // Given: a fully covered fixture whose mapping lists a GPU type the pinned 0.x enum lacks.
  // When: the CLI checks it.
  const result = checkFixture(context, 'py', '', (mapping) => { mapping.gpu.v0Types.Z9 = 'Z9'; });
  // Then: both 0.x API clients' enums are reported.
  assert.equal(result.status, 1);
  assert.match(result.stderr, /gpu\.v0Types: .* is not the pinned GpuType in api-client-python\/daytona_api_client\/models\/gpu_type\.py/);
  assert.match(result.stderr, /gpu\.v0Types: .* is not the pinned GpuType in api-client\/src\/models\/gpu-type\.ts/);
});

test('reports a v0 GPU type whose value is not the pinned value', (context) => {
  // Given: a fully covered fixture whose mapping keeps every pinned member but changes one value.
  // When: the CLI checks it.
  const result = checkFixture(context, 'py', '', (mapping) => { mapping.gpu.v0Types.H100 = 'H-100'; });
  // Then: both 0.x API clients' enums are reported.
  assert.equal(result.status, 1);
  assert.match(result.stderr, /gpu\.v0Types: .*"H100":"H-100".* is not the pinned GpuType in api-client-python\/daytona_api_client\/models\/gpu_type\.py/);
  assert.match(result.stderr, /gpu\.v0Types: .*"H100":"H-100".* is not the pinned GpuType in api-client\/src\/models\/gpu-type\.ts/);
});

test('reports v0 GPU types in another order as current', (context) => {
  // Given: a fully covered fixture whose mapping lists the pinned GPU types in reverse order.
  // When: the CLI checks it.
  const result = checkFixture(context, 'py', '', (mapping) => {
    mapping.gpu.v0Types = Object.fromEntries(Object.entries(mapping.gpu.v0Types).reverse());
  });
  // Then: nothing is reported.
  assert.equal(result.status, 0, result.stderr);
});

test('reports GPU classes that are not v0 exports', (context) => {
  // Given: a fixture whose 0.x roots no longer export a resources class (Python) and GpuType (TypeScript).
  // When: the CLI checks it.
  const result = checkFixture(context, 'py', '', (mapping) => {
    mapping.v0Exports.py = mapping.v0Exports.py.filter((name) => name !== 'CreateSandboxResources');
    mapping.v0Exports.ts = mapping.v0Exports.ts.filter((name) => name !== 'GpuType');
  });
  // Then: each missing class is named for its language.
  assert.equal(result.status, 1);
  assert.match(result.stderr, /^gpu\.py: CreateSandboxResources is not a v0 export$/m);
  assert.match(result.stderr, /^gpu\.ts: GpuType is not a v0 export$/m);
});

test('reports a missing 0.x GpuType enum file', (context) => {
  // Given: a fixture without the TypeScript API client's GpuType.
  // When: the CLI checks it.
  const result = checkFixture(context, 'py', '', () => {}, ['v0/api-client/src/models/gpu-type.ts']);
  // Then: the missing file is reported, and the Python one is still checked.
  assert.equal(result.status, 1);
  assert.equal(result.stderr.trim(), 'gpu.v0Types: api-client/src/models/gpu-type.ts not found');
});

test('reports a missing 0.x Python GpuType enum file', (context) => {
  // Given: a fixture without the Python API client's GpuType.
  // When: the CLI checks it.
  const result = checkFixture(context, 'py', '', () => {}, ['v0/api-client-python/daytona_api_client/models/gpu_type.py']);
  // Then: the missing file is reported, and the TypeScript one is still checked.
  assert.equal(result.status, 1);
  assert.equal(result.stderr.trim(), 'gpu.v0Types: api-client-python/daytona_api_client/models/gpu_type.py not found');
});

for (const [name, mutate, expected] of [
  ['a direct row without a rewrite', (mapping) => { delete mapping.suggestions.find((row) => row.category === 'direct').rewrite; },
    /\$\.suggestions\[\d+\]: missing rewrite/],
  ['a differs row with a rewrite', (mapping) => {
    const direct = mapping.suggestions.find((row) => row.category === 'direct');
    mapping.suggestions.find((row) => row.category === 'differs').rewrite = direct.rewrite;
  }, /\$\.suggestions\[\d+\]: matches a disallowed shape/],
  ['a rewrite template not on its receiver', (mapping) => {
    mapping.suggestions.find((row) => row.category === 'direct').rewrite.py = 'write_stdin({0})';
  }, /\$\.suggestions\[\d+\]\.rewrite\.py: invalid format/],
  ['a mapping without v2Receivers', (mapping) => { delete mapping.v2Receivers; }, /^\$: missing v2Receivers$/m],
  ['an empty TypeScript type list on an unused v2 receiver', (mapping) => { mapping.v2Receivers.unused = { py: { types: ['ProcessHandle'] }, ts: { types: [] } }; },
    /\$\.v2Receivers\.unused\.ts\.types: expected at least 1 items/],
  ['an empty Python type list on an unused v2 receiver', (mapping) => { mapping.v2Receivers.unused = { py: { types: [] }, ts: { types: ['ProcessHandle'] } }; },
    /\$\.v2Receivers\.unused\.py\.types: expected at least 1 items/],
  ['a v2 receiver without Python types', (mapping) => { delete mapping.v2Receivers.processHandle.py.types; },
    /\$\.v2Receivers\.processHandle\.py: missing types/],
]) {
  test(`refuses ${name} in the mapping schema`, (context) => {
    // Given: the shipped mapping with one invalid direct-rewrite shape.
    // When: the CLI validates it.
    const result = checkFixture(context, 'py', '', mutate);
    // Then: the schema rejects it before any surface check.
    assert.equal(result.status, 1);
    assert.match(result.stderr, expected);
  });
}

function checkFixture(context, language, declaration, mutate = () => {}, omit = []) {
  const root = mkdtempSync(join(tmpdir(), 'v0-surface-'));
  context.after(() => rmSync(root, { recursive: true, force: true }));
  const put = (name, text) => {
    if (omit.includes(name)) return;
    mkdirSync(dirname(join(root, name)), { recursive: true });
    writeFileSync(join(root, name), text);
  };
  const mapping = JSON.parse(readFileSync(new URL('../mapping/mapping.json', import.meta.url), 'utf8'));
  for (const lang of ['py', 'ts']) mapping.movedClientMembers[lang] = mapping.receivers.client[lang].members.filter((name) => name !== 'close');
  // Snapshot before mutate: the 0.x enum fixtures keep the shipped values, so the
  // tests that change mapping.gpu.v0Types see a mismatch.
  const gpuTypes = Object.entries(mapping.gpu.v0Types);
  mutate(mapping);
  put('upgrade/mapping/mapping.json', JSON.stringify(mapping));
  copyFileSync(new URL('../mapping/mapping.schema.json', import.meta.url), join(root, 'upgrade/mapping/mapping.schema.json'));
  mkdirSync(join(root, 'upgrade/scripts'));
  copyFileSync(new URL('check-v0-surface.mjs', import.meta.url), join(root, 'upgrade/scripts/check-v0-surface.mjs'));
  for (const name of ['root-ts-exports.mjs', 'v0-ts-exports.mjs']) {
    symlinkSync(fileURLToPath(new URL(name, import.meta.url)), join(root, 'upgrade/scripts', name));
  }
  for (const lang of ['py', 'ts']) {
    const classes = new Map();
    for (const metadata of Object.values(mapping.receivers)) {
      for (const name of metadata[lang].types) classes.set(name, metadata[lang].members);
    }
    const client = mapping.receivers.client[lang].types[0];
    const text = [...classes].map(([name, members]) => {
      const methods = members.map((method) => lang === 'py'
        ? `    def ${method}(self):\n        pass\n` : `  public ${method}() {}\n`).join('');
      const extra = lang === language && name === client ? declaration : '';
      return lang === 'py' ? `class ${name}:\n${methods}${extra}    def _private_helper(self):\n        pass\n`
        : `export class ${name} {\n${methods}${extra}  private _privateHelper() {}\n}\n`;
    }).join('\n');
    put(lang === 'py' ? 'v0/sdk-python/src/daytona/fixture.py' : 'v0/sdk-typescript/src/fixture.ts', text);
  }
  put('v0/sdk-python/src/daytona/__init__.py', `__all__ = ${JSON.stringify(mapping.v0Exports.py)}`);
  put('v0/sdk-typescript/src/index.ts', `export { ${mapping.v0Exports.ts.join(', ')} } from './exports'`);
  put('v0/sdk-typescript/src/exports.ts', mapping.v0Exports.ts.map((name) => `export const ${name} = {};`).join('\n'));
  put('v0/api-client-python/daytona_api_client/models/gpu_type.py', `class GpuType(str, Enum):\n${gpuTypes.map(([name, value]) => `    ${name} = '${value}'\n`).join('')}    UNKNOWN_DEFAULT_OPEN_API = 'unknown_default_open_api'\n`);
  put('v0/api-client/src/models/gpu-type.ts', `export const GpuType = {\n${gpuTypes.map(([name, value]) => `    ${name}: '${value}',\n`).join('')}    UNKNOWN_DEFAULT_OPEN_API: '11184809'\n} as const;\n`);
  for (const component of ['sdk-python', 'sdk-typescript', 'scripts']) {
    symlinkSync(fileURLToPath(new URL(`../../${component}`, import.meta.url)), join(root, component));
  }
  return spawnSync(process.execPath, [join(root, 'upgrade/scripts/check-v0-surface.mjs'), '--src', join(root, 'v0')], { encoding: 'utf8' });
}
