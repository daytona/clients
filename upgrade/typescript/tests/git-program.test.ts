/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { execFileSync, spawnSync } from 'node:child_process';
import { chmodSync, existsSync, mkdirSync, readFileSync, realpathSync, symlinkSync, writeFileSync } from 'node:fs';
import { delimiter, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { gitProgram, gitSafety } from '../src/safety.js';
import { contents, temporaryProject } from './helpers.js';

const cli = fileURLToPath(new URL('../dist/cli.js', import.meta.url));
const windows = process.platform === 'win32';
const program = windows ? 'git.exe' : 'git';
/** A directory link: a junction on Windows, which needs no privilege; the type is ignored elsewhere. */
function linkDirectory(target: string, link: string): void {
  symlinkSync(target, link, 'junction');
}

const originalPath = Object.entries(process.env).find(([key]) => key.toUpperCase() === 'PATH')?.[1] ?? '';

afterEach(() => vi.unstubAllEnvs());

/** The environment with PATH replaced, whatever the case of the inherited key. */
function withPath(path: string, extra: NodeJS.ProcessEnv = {}): NodeJS.ProcessEnv {
  return { ...Object.fromEntries(Object.entries(process.env).filter(([key]) => key.toUpperCase() !== 'PATH')), PATH: path, ...extra };
}

/**
 * A file named like Git. On Linux and macOS it is a script that records in `marker` that it ran. On Windows it is not a
 * valid program: starting it fails, so the end-to-end tests check what the installed Git answered instead.
 */
function plantGit(directory: string, marker: string): void {
  mkdirSync(directory, { recursive: true });
  if (windows) writeFileSync(join(directory, program), 'not a program\n');
  else {
    writeFileSync(join(directory, program), `#!/bin/sh\necho ran >> "${marker}"\nexit 1\n`);
    chmodSync(join(directory, program), 0o755);
  }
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
    const inside = [...new Set([join(project, 'node_modules', '.bin'), join(checkout, 'node_modules', '.bin'), join(project, '.venv', 'bin')])];
    for (const directory of [...inside, installed]) plantGit(directory, join(scratch, 'marker'));
    vi.stubEnv('PATH', [...inside, installed].join(delimiter));
    // When
    const git = gitProgram(project);
    // Then
    expect(git).toBe(join(installed, program));
  });

  it('skips an entry that a directory link places in the project', () => {
    // Given a PATH entry that links into the project.
    const root = temporaryProject();
    const scratch = temporaryProject();
    const installed = join(scratch, 'installed');
    plantGit(join(root, 'tools'), join(scratch, 'marker'));
    plantGit(installed, join(scratch, 'marker'));
    linkDirectory(join(root, 'tools'), join(scratch, 'linked'));
    vi.stubEnv('PATH', [join(scratch, 'linked'), installed].join(delimiter));
    // When
    const git = gitProgram(root);
    // Then
    expect(git).toBe(join(installed, program));
  });

  it.skipIf(windows)('skips a Git that a file link places in the project', () => {
    // Given an entry outside the project whose git links into the project.
    const root = temporaryProject();
    const scratch = temporaryProject();
    const installed = join(scratch, 'installed');
    plantGit(join(root, 'tools'), join(scratch, 'marker'));
    plantGit(installed, join(scratch, 'marker'));
    mkdirSync(join(scratch, 'shims'));
    symlinkSync(join(root, 'tools', 'git'), join(scratch, 'shims', 'git'));
    vi.stubEnv('PATH', [join(scratch, 'shims'), installed].join(delimiter));
    // When
    const git = gitProgram(root);
    // Then
    expect(git).toBe(join(installed, program));
  });

  it('finds the Git checkout through the real path of a linked project', () => {
    // Given a link to a package of a checkout, and Git in another directory of that checkout.
    const scratch = realpathSync.native(temporaryProject());
    const checkout = join(scratch, 'repo');
    mkdirSync(join(checkout, '.git'), { recursive: true });
    mkdirSync(join(checkout, 'packages', 'app'), { recursive: true });
    const installed = join(scratch, 'installed');
    plantGit(join(checkout, 'tools'), join(scratch, 'marker'));
    plantGit(installed, join(scratch, 'marker'));
    linkDirectory(join(checkout, 'packages', 'app'), join(scratch, 'app'));
    vi.stubEnv('PATH', [join(checkout, 'tools'), installed].join(delimiter));
    // When
    const git = gitProgram(join(scratch, 'app'));
    // Then
    expect(git).toBe(join(installed, program));
  });

  it('skips an entry that names the target of a linked node_modules or .venv directly', () => {
    // Given node_modules and .venv directories of the project that link elsewhere, and PATH naming their targets.
    const root = temporaryProject();
    const scratch = realpathSync.native(temporaryProject());
    const installed = join(scratch, 'installed');
    for (const name of ['modules', 'environment']) plantGit(join(scratch, name, name === 'modules' ? '.bin' : 'bin'), join(scratch, 'marker'));
    plantGit(installed, join(scratch, 'marker'));
    linkDirectory(join(scratch, 'modules'), join(root, 'node_modules'));
    linkDirectory(join(scratch, 'environment'), join(root, '.venv'));
    vi.stubEnv('PATH', [join(scratch, 'modules', '.bin'), join(scratch, 'environment', 'bin'), installed].join(delimiter));
    // When
    const git = gitProgram(root);
    // Then
    expect(git).toBe(join(installed, program));
  });

  it('skips venv/bin and venv/Scripts of a directory above the project', () => {
    // Given Git in the venv of a directory above a project that has no .git.
    const scratch = realpathSync.native(temporaryProject());
    const root = join(scratch, 'packages', 'app');
    mkdirSync(root, { recursive: true });
    const installed = join(scratch, 'installed');
    const environment = [join(scratch, 'venv', 'bin'), join(scratch, 'venv', 'Scripts')];
    for (const directory of [...environment, installed]) plantGit(directory, join(scratch, 'marker'));
    vi.stubEnv('PATH', [...environment, installed].join(delimiter));
    // When
    const git = gitProgram(root);
    // Then
    expect(git).toBe(join(installed, program));
  });

  it.skipIf(windows)('refuses rather than starting an unexecutable Git when a skipped entry holds one', () => {
    // Given an allowed entry whose git cannot be executed, and Git in the project's node_modules/.bin.
    const root = temporaryProject();
    const blocked = temporaryProject({ git: '#!/bin/sh\nexit 0\n' });
    plantGit(join(root, 'node_modules', '.bin'), join(blocked, 'marker'));
    vi.stubEnv('PATH', [blocked, join(root, 'node_modules', '.bin')].join(delimiter));
    // When
    const safety = gitSafety(root, false);
    // Then
    expect(gitProgram(root)).toBeUndefined();
    expect(safety.refusal?.reason).toBe('git-in-project');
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
    for (const file of [join(installed, 'git.com'), join(installed, 'git.exe'), join(rooted, 'git.exe')]) writeFileSync(file, 'not a program\n');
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
      { cwd: scratch, encoding: 'utf8', env: withPath(join(root, 'node_modules', '.bin')) });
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

describe('a project given through a directory link', () => {
  it('never runs Git from node_modules/.bin next to the link', () => {
    // Given a repository reached through links/app, and Git in links/node_modules/.bin, listed by absolute path.
    const scratch = realpathSync.native(temporaryProject());
    const marker = join(scratch, 'marker');
    const real = join(scratch, 'real', 'app');
    mkdirSync(real, { recursive: true });
    writeFileSync(join(real, 'package.json'), '{"dependencies":{"@daytona/sdk":"^0.224.0"}}');
    writeFileSync(join(real, 'index.ts'), "import { Daytona } from '@daytona/sdk'; new Daytona().create();");
    execFileSync('git', ['init', '-q', real]);
    mkdirSync(join(scratch, 'links'));
    linkDirectory(real, join(scratch, 'links', 'app'));
    const tools = join(scratch, 'links', 'node_modules', '.bin');
    plantGit(tools, marker);
    mkdirSync(join(scratch, 'elsewhere'));
    // When
    const result = spawnSync(process.execPath, [cli, join(scratch, 'links', 'app'), '--json', '--yes'],
      { cwd: join(scratch, 'elsewhere'), encoding: 'utf8', env: withPath([tools, originalPath].join(delimiter)) });
    // Then the installed Git answered: the untracked files refuse the write.
    expect(existsSync(marker), 'a program next to the link ran as Git').toBe(false);
    expect(result.status, result.stderr).toBe(2);
    expect(JSON.parse(result.stdout).refused).toMatchObject({ reason: 'dirty-tree' });
  });
});

describe('a project outside any Git checkout', () => {
  it.each(['inside the project', 'from the repository root'] as const)(
    'never runs Git from node_modules/.bin or .venv above the project, started %s', start => {
      // Given a copy of a repository without .git, Git in its root node_modules/.bin and .venv, and PATH as npx (and an
      // activated environment) build it: the node_modules/.bin of the working directory and every directory above it.
      const scratch = temporaryProject();
      const repository = realpathSync.native(scratch);
      const marker = join(repository, 'marker');
      const root = join(repository, 'packages', 'app');
      mkdirSync(root, { recursive: true });
      writeFileSync(join(root, 'package.json'), '{"dependencies":{"@daytona/sdk":"^0.224.0"}}');
      writeFileSync(join(root, 'index.ts'), "import { Daytona } from '@daytona/sdk'; new Daytona().create();");
      for (const directory of [join(repository, 'node_modules', '.bin'), join(repository, '.venv', 'bin')]) plantGit(directory, marker);
      const cwd = start === 'inside the project' ? root : repository;
      let npx: string[] = [];
      for (let directory = cwd; ; directory = join(directory, '..')) {
        npx.push(join(directory, 'node_modules', '.bin'));
        if (directory === repository) break;
      }
      npx = [...npx, join(repository, '.venv', 'bin')];
      // When
      const result = spawnSync(process.execPath, [cli, start === 'inside the project' ? '.' : root, '--json', '--yes'],
        { cwd, encoding: 'utf8', env: withPath([...npx, originalPath].join(delimiter)) });
      // Then the installed Git answered that this is no repository, and the write went ahead with that note.
      expect(existsSync(marker), 'a program from node_modules/.bin or .venv ran as Git').toBe(false);
      expect(result.status, result.stderr).toBe(0);
      expect(JSON.parse(result.stdout).nextSteps).toContain('Not a Git repository; review the changes and keep a backup.');
    });
});

describe('Git calls never start a program from the project or the working directory', () => {
  const runs = (['write', '--dry', '--force'] as const).flatMap(mode =>
    (['inside', 'outside'] as const).flatMap(start => [true, false].map(pathListsThem => ({ mode, start, pathListsThem }))));
  it.each(runs)('$mode, started $start the project, PATH lists them: $pathListsThem', ({ mode, start, pathListsThem }) => {
    // Given a repository with untracked SDK code and a program named Git in the project, in bin/ and in the working
    // directory. Two answers show that the installed Git ran, even where a planted program cannot record that it ran:
    // the project sits under a directory named deploy, and only Git's checkout root keeps values.yaml (with a custom
    // URL that would refuse the run) from counting as deployment configuration; and only Git's ignore check keeps
    // ignored.ts unchanged.
    const scratch = temporaryProject();
    const base = join(scratch, 'deploy', 'app');
    const sdk = "import { Daytona } from '@daytona/sdk'; new Daytona().create();";
    const files = { 'package.json': '{"dependencies":{"@daytona/sdk":"^0.224.0"}}', 'index.ts': sdk, 'ignored.ts': sdk,
      '.gitignore': 'ignored.ts\n', 'values.yaml': 'DAYTONA_API_URL: https://daytona.internal.example/api\n' };
    mkdirSync(base, { recursive: true });
    for (const [file, text] of Object.entries(files)) writeFileSync(join(base, file), text);
    // Git reports the long form of a path that the temporary directory may name in its short (8.3) form.
    const root = realpathSync.native(base);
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
      { cwd, encoding: 'utf8', env: withPath(path) });
    // Then the installed Git answered: a write is refused for the untracked files, the other modes proceed.
    expect(existsSync(marker), 'a program from the project or the working directory ran as Git').toBe(false);
    expect(result.status, result.stderr).toBe(mode === 'write' ? 2 : 0);
    const report = JSON.parse(result.stdout);
    if (mode === 'write') expect(report.refused).toMatchObject({ reason: 'dirty-tree' });
    else {
      expect(report.refused).toBeUndefined();
      expect(report.changedFiles).toContain('index.ts');
      expect(report.changedFiles).not.toContain('ignored.ts');
      expect(readFileSync(join(root, 'ignored.ts'), 'utf8')).toBe(sdk);
    }
  });
});
