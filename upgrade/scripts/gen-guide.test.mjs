/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';

function guide(context, mutate) {
  const root = mkdtempSync(join(tmpdir(), 'gen-guide-'));
  context.after(() => rmSync(root, { recursive: true, force: true }));
  mkdirSync(join(root, 'scripts'));
  mkdirSync(join(root, 'mapping'));
  for (const name of ['gen-guide.mjs', 'optional-arguments.mjs']) copyFileSync(new URL(name, import.meta.url), join(root, 'scripts', name));
  const mapping = JSON.parse(readFileSync(new URL('../mapping/mapping.json', import.meta.url), 'utf8'));
  mutate(mapping);
  writeFileSync(join(root, 'mapping/mapping.json'), JSON.stringify(mapping));
  const result = spawnSync(process.execPath, [join(root, 'scripts/gen-guide.mjs')], { encoding: 'utf8' });
  assert.equal(result.status, 0, result.stderr);
  return readFileSync(join(root, 'MIGRATION.md'), 'utf8');
}

test('renders each direct row\'s v2 call in the direct rows section', (context) => {
  // Given / When: the shipped mapping.
  const text = guide(context, () => {});
  // Then
  assert.match(text, /\| Python \| `handle\.send_input\(arg0\)` on ProcessHandle \/ AsyncProcessHandle \| `handle\.write_stdin\(arg0\)` \|/);
  assert.match(text, /\| TypeScript \| `handle\.sendInput\(arg0\)` on ProcessHandle \| `handle\.writeStdin\(arg0\)` \|/);
});

test('says so when no row is direct', (context) => {
  // Given: the mapping with its direct row demoted to differs.
  const text = guide(context, (mapping) => {
    for (const row of mapping.suggestions) {
      if (row.category !== 'direct') continue;
      row.category = 'differs';
      delete row.rewrite;
    }
  });
  // Then
  assert.match(text, /^No row is direct in this release\.$/m);
  assert.doesNotMatch(text, /0\.x call on a v2 object/);
});
