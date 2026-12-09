/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { spawn, spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { expect, it } from 'vitest';
import { contents, invoke, temporaryProject } from './helpers.js';

const cli = fileURLToPath(new URL('../dist/cli.js', import.meta.url));

it.skipIf(process.platform === 'win32').each(['--print', '--dry'])('exits cleanly when the %s reader closes early', async flag => {
  // Given a preview larger than the pipe buffer, consumed by a reader that closes after the first chunk.
  const root = temporaryProject({ 'package.json': JSON.stringify({
    dependencies: { '@daytonaio/sdk': '0.224.0' }, description: 'x'.repeat(512_000),
  }) });
  // When
  const child = spawn(process.execPath, [cli, root, '--force', '--yes', flag], { stdio: ['ignore', 'pipe', 'pipe'] });
  let stderr = '';
  child.stderr.setEncoding('utf8').on('data', (chunk: string) => { stderr += chunk; });
  child.stdout.once('data', () => child.stdout.destroy());
  const status = await new Promise<number | null>((resolve, reject) => {
    child.once('error', reject);
    child.once('close', code => resolve(code));
  });
  // Then
  expect(status, stderr).toBe(0);
  expect(stderr).toBe('');
});

it('separates printed files and the report when files have no final newline', async () => {
  // Given
  const root = temporaryProject({
    'first.ts': "import { Daytona } from '@daytonaio/sdk'; new Daytona().list();",
    'second.ts': "import { Daytona } from '@daytonaio/sdk'; new Daytona().list();",
  });
  // When
  const result = await invoke(root, ['--print']);
  // Then
  expect(result.output).toContain('.v0.list();\n--- second.ts\n');
  expect(result.output).toContain('.v0.list();\nWould change');
});

it('emits a project-relative dry patch that git apply accepts', async () => {
  // Given
  const root = temporaryProject({ 'nested/app.ts': "import { Daytona } from '@daytonaio/sdk'; new Daytona().list();\n" });
  const preview = await invoke(root, ['--dry']);
  const patch = preview.output.slice(0, preview.output.indexOf('Would change'));
  // When
  const applied = spawnSync('git', ['apply', '-'], { cwd: root, input: patch, encoding: 'utf8' });
  // Then
  expect(applied.status, applied.stderr).toBe(0);
  expect(patch).toContain('--- a/nested/app.ts\n+++ b/nested/app.ts\n');
  expect(patch).not.toContain(root);
  expect(contents(root)['nested/app.ts']).toContain('new Daytona().v0.list()');
});
