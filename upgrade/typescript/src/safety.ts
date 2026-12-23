/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { spawnSync } from 'node:child_process';
import { accessSync, constants, existsSync, realpathSync, statSync } from 'node:fs';
import { dirname, isAbsolute, join, resolve, sep } from 'node:path';
import type { Refusal } from './model.js';
import { UpgradeError } from './model.js';

const repositoryVariables = new Set(['GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_OBJECT_DIRECTORY',
  'GIT_ALTERNATE_OBJECT_DIRECTORIES', 'GIT_COMMON_DIR', 'GIT_CEILING_DIRECTORIES']);
const missingGit = 'Git is not installed; review the changes and keep a backup.';
const skippedGit = 'Git was found only inside the project, its Git checkout or the current directory, which the tool does not run. Put an installed Git on PATH, or run with --force.';

/** Windows environment names are case-insensitive; preserve unrelated keys verbatim. */
export function gitEnvironment(): NodeJS.ProcessEnv {
  return Object.fromEntries(Object.entries(process.env).filter(([key]) => !repositoryVariables.has(key.toUpperCase())));
}

function directoryKey(directory: string): string {
  let path: string;
  try { path = realpathSync.native(directory); } catch { path = resolve(directory); }
  return process.platform === 'win32' ? path.toLowerCase() : path;
}

function within(key: string, tree: string): boolean {
  return key === tree || key.startsWith(tree.endsWith(sep) ? tree : tree + sep);
}

/** The project and the Git checkout that holds it: the closest directory at or above the project with a `.git`. */
function projectTrees(project: string): readonly string[] {
  let directory = resolve(project);
  while (!existsSync(join(directory, '.git')) && dirname(directory) !== directory) directory = dirname(directory);
  return [...new Set([project, ...(existsSync(join(directory, '.git')) ? [directory] : [])].map(directoryKey))];
}

/** A PATH entry that names one directory whatever the working directory is (on Windows: a drive or UNC root). */
function absoluteEntry(entry: string): boolean {
  return process.platform === 'win32' ? /^(?:[A-Za-z]:[\\/]|[\\/]{2}[^\\/])/.test(entry) : isAbsolute(entry);
}

function regularFile(path: string): boolean {
  try { return statSync(path).isFile(); } catch { return false; }
}

function executable(path: string): boolean {
  if (process.platform === 'win32') return true;
  try { accessSync(path, constants.X_OK); return true; } catch { return false; }
}

function gitLookup(project: string): { readonly program: string | undefined; readonly skipped: boolean } {
  const windows = process.platform === 'win32';
  const trees = projectTrees(project);
  let cwd: string | undefined;
  try { cwd = directoryKey(process.cwd()); } catch { /* a removed working directory holds no program */ }
  const entries = (process.env['PATH'] ?? (windows ? '' : '/usr/bin:/bin')).split(windows ? ';' : ':')
    .map(entry => windows ? entry.replaceAll('"', '') : entry);
  const extensions = windows ? (() => {
    const listed = [...new Set((process.env['PATHEXT'] ?? '.COM;.EXE;.BAT;.CMD').split(';').map(extension => extension.trim().toLowerCase()))]
      .filter(extension => extension === '.com' || extension === '.exe');
    return listed.length ? listed : ['.com', '.exe'];
  })() : [''];
  let fallback: string | undefined;
  let skipped = false;
  for (const entry of entries) {
    const allowed = absoluteEntry(entry) && (key => key !== cwd && !trees.some(tree => within(key, tree)))(directoryKey(entry));
    for (const extension of extensions) {
      const candidate = join(entry, `git${extension}`);
      if (!regularFile(candidate)) continue;
      if (!allowed) skipped = true;
      else if (executable(candidate)) return { program: candidate, skipped };
      else fallback ??= candidate;
    }
  }
  return { program: fallback, skipped };
}

/**
 * The installed Git as an absolute path, or `undefined` when PATH has none.
 *
 * Git is never started by its bare name: Windows looks a bare name up in the working directory before PATH, so a
 * `git.exe` shipped in the project would run instead. Only absolute PATH entries are searched (on Windows with the
 * PATHEXT extensions a program can be started with directly, `.com` and `.exe`). Entries naming the working directory
 * are skipped, and so are entries inside the project or the Git checkout that holds it, such as the
 * `node_modules/.bin` directories npx adds to PATH or an activated virtual environment. A regular file that is not
 * executable is returned only when no executable one exists, so starting it reports why it cannot run.
 */
export function gitProgram(project: string): string | undefined {
  return gitLookup(project).program;
}

export function gitSafety(root: string, force: boolean): { readonly refusal?: Refusal; readonly note?: string } {
  if (force) return {};
  const { program: git, skipped } = gitLookup(root);
  if (!git) return skipped ? { refusal: { reason: 'git-in-project', message: skippedGit } } : { note: missingGit };
  const env = gitEnvironment();
  const status = spawnSync(git, ['-C', root, 'status', '--porcelain', '--untracked-files=all'], { encoding: 'utf8', env: { ...env, LC_ALL: 'C', LANG: 'C' } });
  const unavailable = { note: 'Not a Git repository; review the changes and keep a backup.' };
  if (status.error && 'code' in status.error && status.error.code === 'ENOENT') return { note: missingGit };
  if (status.error) throw status.error;
  if (status.status !== 0) {
    if (status.stderr.includes('not a git repository')) return unavailable;
    throw new UpgradeError(`Git safety check failed: ${status.stderr.trim()}`);
  }
  if (status.stdout.trim()) return { refusal: { reason: 'dirty-tree', message: 'Git tree has uncommitted changes. Commit or stash them, or run with --force.' } };
  return {};
}
