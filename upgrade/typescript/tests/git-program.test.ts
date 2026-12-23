/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { execFileSync, spawnSync } from 'node:child_process';
import { chmodSync, copyFileSync, existsSync, linkSync, mkdirSync, writeFileSync } from 'node:fs';
import { delimiter, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { gitProgram, gitSafety } from '../src/safety.js';
import { contents, temporaryProject } from './helpers.js';

const cli = fileURLToPath(new URL('../dist/cli.js', import.meta.url));
const windows = process.platform === 'win32';
const program = windows ? 'git.exe' : 'git';
const originalPath = Object.entries(process.env).find(([key]) => key.toUpperCase() === 'PATH')?.[1] ?? '';

afterEach(() => vi.unstubAllEnvs());

/** The environment with PATH replaced, whatever the case of the inherited key. */
function withPath(path: string, extra: NodeJS.ProcessEnv = {}): NodeJS.ProcessEnv {
  return { ...Object.fromEntries(Object.entries(process.env).filter(([key]) => key.toUpperCase() !== 'PATH')), PATH: path, ...extra };
}

/** A copy of Node.js under another name: a hard link where the file system allows one. */
function nodeAs(destination: string): void {
  try { linkSync(process.execPath, destination); } catch { copyFileSync(process.execPath, destination); }
}

/**
 * A program named like Git that records that it ran. On Windows it is a copy of Node.js that loads a preload script
 * from NODE_OPTIONS, which acts only when the running executable is named git.
 */
function plantGit(directory: string, marker: string): void {
  mkdirSync(directory, { recursive: true });
  if (windows) nodeAs(join(directory, program));
  else {
    writeFileSync(join(directory, program), `#!/bin/sh\necho ran >> "${marker}"\nexit 1\n`);
    chmodSync(join(directory, program), 0o755);
  }
}

function markerOptions(marker: string, scratch: string): NodeJS.ProcessEnv {
  if (!windows) return {};
  const preload = join(scratch, 'git-marker.cjs');
  writeFileSync(preload, `const path = require('node:path');\nif (path.basename(process.execPath).toLowerCase().startsWith('git')) {\n  require('node:fs').appendFileSync(${JSON.stringify(marker)}, 'ran\\n');\n  process.exit(1);\n}\n`);
  // NODE_OPTIONS reads a backslash in a quoted value as an escape, so the path is written with forward slashes.
  return { NODE_OPTIONS: `--require "${preload.replaceAll('\\', '/')}"` };
}

describe('gitProgram', () => {
  it('skips the project directory, relative entries and empty entries', () => {
    // Given
    const root = temporaryProject();
    const scratch = temporaryProject();
    const installed = join(scratch, 'installed');
    plantGit(root, join(scratch, 'marker'));
    plantGit(join(root, 'bin'), join(scratch, 'marker'));
    plantGit(installed, join(scratch, 'marker'));
    vi.stubEnv('PATH', [root, '', '.', 'bin', installed].join(delimiter));
    // When
    const git = gitProgram(root);
    // Then
    expect(git).toBe(join(installed, program));
  });

  it('refuses a write when only the project directory and relative entries hold Git', () => {
    // Given
    const root = temporaryProject();
    plantGit(root, join(root, 'marker'));
    vi.stubEnv('PATH', [root, '.', ''].join(delimiter));
    // When
    const git = gitProgram(root);
    // Then
    expect(git).toBeUndefined();
    expect(gitSafety(root, false).refusal?.reason).toBe('git-in-project');
  });

  it('keeps the missing-Git note when no PATH entry holds Git', () => {
    // Given
    const root = temporaryProject();
    vi.stubEnv('PATH', [root, '.', '', temporaryProject()].join(delimiter));
    // When
    const safety = gitSafety(root, false);
    // Then
    expect(safety).toEqual({ note: 'Git is not installed; review the changes and keep a backup.' });
  });

  it.each(['project', 'subdirectory'] as const)('skips absolute entries inside the %s and its Git checkout', target => {
    // Given a checkout whose node_modules/.bin and .venv directories hold Git, listed in PATH by absolute path, as npx
    // and an activated environment do.
    const checkout = temporaryProject({ '.git/HEAD': 'ref: refs/heads/main\n' });
    const scratch = temporaryProject();
    const installed = join(scratch, 'installed');
    const project = target === 'project' ? checkout : join(checkout, 'packages', 'app');
    const inside = [join(project, 'node_modules', '.bin'), join(checkout, 'node_modules', '.bin'), join(project, '.venv', 'bin')];
    for (const directory of [...inside, installed]) plantGit(directory, join(scratch, 'marker'));
    vi.stubEnv('PATH', [...inside, installed].join(delimiter));
    // When
    const git = gitProgram(project);
    // Then
    expect(git).toBe(join(installed, program));
  });

  it.skipIf(windows)('prefers a later executable Git over an earlier file that cannot be executed', () => {
    // Given
    const blocked = temporaryProject({ git: '#!/bin/sh\nexit 0\n' });
    const installed = temporaryProject();
    plantGit(installed, join(installed, 'marker'));
    const root = temporaryProject();
    vi.stubEnv('PATH', [blocked, installed].join(delimiter));
    // When
    const git = gitProgram(root);
    // Then
    expect(git).toBe(join(installed, 'git'));
  });

  it.runIf(windows)('reads quoted entries, uses PATHEXT order and skips entries without a drive', () => {
    // Given
    const root = temporaryProject();
    const installed = temporaryProject();
    const rooted = temporaryProject();
    nodeAs(join(installed, 'git.com'));
    nodeAs(join(installed, 'git.exe'));
    nodeAs(join(rooted, 'git.exe'));
    vi.stubEnv('PATH', [rooted.slice(2), `"${installed}"`].join(';'));
    vi.stubEnv('PATHEXT', '.BAT;.EXE;.COM');
    // When
    const git = gitProgram(root);
    // Then
    expect(git?.toLowerCase()).toBe(join(installed, 'git.exe').toLowerCase());
  });
});

describe('a Git found only where it is not run', () => {
  it.each([false, true])('refuses a write without changing files, force %s', force => {
    // Given Git only in the project's node_modules/.bin, listed by absolute path.
    const root = temporaryProject({
      'package.json': '{"dependencies":{"@daytona/sdk":"^0.224.0"}}',
      'index.ts': "import { Daytona } from '@daytona/sdk'; new Daytona().create();",
    });
    const scratch = temporaryProject();
    const marker = join(scratch, 'marker');
    plantGit(join(root, 'node_modules', '.bin'), marker);
    const before = contents(root);
    // When
    const result = spawnSync(process.execPath, [cli, root, '--json', '--yes', ...(force ? ['--force'] : [])],
      { cwd: scratch, encoding: 'utf8', env: withPath(join(root, 'node_modules', '.bin'), markerOptions(marker, scratch)) });
    // Then
    expect(existsSync(marker)).toBe(false);
    if (force) {
      expect(result.status, result.stderr).toBe(0);
      expect(contents(root)['index.ts']).toContain('new Daytona().v0.create()');
    } else {
      expect(result.status, result.stderr).toBe(2);
      expect(JSON.parse(result.stdout).refused).toMatchObject({ reason: 'git-in-project' });
      expect(contents(root)).toEqual(before);
    }
  });
});

describe('Git calls never start a program from the project or the working directory', () => {
  const runs = (['write', '--dry', '--force'] as const).flatMap(mode =>
    (['inside', 'outside'] as const).flatMap(start => [true, false].map(pathListsThem => ({ mode, start, pathListsThem }))));
  it.each(runs)('$mode, started $start the project, PATH lists them: $pathListsThem', ({ mode, start, pathListsThem }) => {
    // Given a repository with untracked SDK code and a program named Git in the project, in bin/ and in the working directory.
    const root = temporaryProject({
      'package.json': '{"dependencies":{"@daytona/sdk":"^0.224.0"}}',
      'index.ts': "import { Daytona } from '@daytona/sdk'; new Daytona().create();",
    });
    const scratch = temporaryProject();
    const marker = join(scratch, 'marker');
    execFileSync('git', ['init', '-q', root]);
    const elsewhere = join(scratch, 'elsewhere');
    const npxBin = join(root, 'node_modules', '.bin');
    for (const directory of [root, join(root, 'bin'), npxBin, elsewhere, join(elsewhere, 'bin')]) plantGit(directory, marker);
    const cwd = start === 'inside' ? root : elsewhere;
    const path = [...(pathListsThem ? new Set([root, cwd, npxBin]) : []), '', '.', 'bin', originalPath].join(delimiter);
    const flags = mode === 'write' ? ['--yes'] : mode === '--force' ? ['--force', '--yes'] : ['--dry'];
    // When
    const result = spawnSync(process.execPath, [cli, start === 'inside' ? '.' : root, '--json', ...flags],
      { cwd, encoding: 'utf8', env: withPath(path, markerOptions(marker, scratch)) });
    // Then the installed Git answered: a write is refused for the untracked files, the other modes proceed.
    expect(existsSync(marker), 'a program from the project or the working directory ran as Git').toBe(false);
    expect(result.status, result.stderr).toBe(mode === 'write' ? 2 : 0);
    if (mode === 'write') expect(JSON.parse(result.stdout).refused).toMatchObject({ reason: 'dirty-tree' });
  });
});
