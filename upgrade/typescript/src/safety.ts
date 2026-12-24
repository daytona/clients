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
const skippedGit = 'Git was found only in PATH entries the tool does not run Git from (the project, its Git checkout, the current directory, or a node_modules, .venv or venv directory). Put an installed Git on PATH, or run with --force.';

/** Windows environment names are case-insensitive; preserve unrelated keys verbatim. */
export function gitEnvironment(): NodeJS.ProcessEnv {
  return Object.fromEntries(Object.entries(process.env).filter(([key]) => !repositoryVariables.has(key.toUpperCase())));
}

const caseless = process.platform === 'win32';
const toolDirectories = ['node_modules', '.venv', 'venv'];

/** A path as written (made absolute) and with its links resolved, in the platform's case rules. */
function pathKeys(path: string): readonly string[] {
  const lexical = resolve(path);
  let real = lexical;
  try { real = realpathSync.native(lexical); } catch { /* a missing path keeps its written form */ }
  return [...new Set([lexical, real].map(key => caseless ? key.toLowerCase() : key))];
}

function within(key: string, tree: string): boolean {
  return key === tree || key.startsWith(tree.endsWith(sep) ? tree : tree + sep);
}

function ancestors(path: string): readonly string[] {
  const chain = [path];
  while (dirname(chain[chain.length - 1]!) !== chain[chain.length - 1]) chain.push(dirname(chain[chain.length - 1]!));
  return chain;
}

/** The closest directory at or above `path` with a `.git`. */
function checkoutOf(path: string): string | undefined {
  return ancestors(path).find(directory => existsSync(join(directory, '.git')));
}

/**
 * The directories whose programs never run as Git: the project, the Git checkout that holds it (the closest
 * directory at or above the project with a `.git`), and the `node_modules`, `.venv` and `venv` directories of the
 * project, the working directory and every directory above them, which npx adds to PATH as `node_modules/.bin` and a
 * Python virtual environment as `bin` or `Scripts`. Each is taken through the path as written and with links
 * resolved, and stored in both forms.
 */
function skippedTrees(project: string, cwd: string | undefined): readonly string[] {
  const projectKeys = pathKeys(project);
  const checkouts = projectKeys.flatMap(key => checkoutOf(key) ?? []);
  const tools = [...projectKeys, ...(cwd === undefined ? [] : pathKeys(cwd))].flatMap(ancestors)
    .flatMap(directory => toolDirectories.map(name => join(directory, name)));
  return [...new Set([...projectKeys, ...checkouts, ...tools].flatMap(pathKeys))];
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
  let cwd: string | undefined;
  try { cwd = process.cwd(); } catch { /* a removed working directory holds no program */ }
  const cwdKeys = cwd === undefined ? [] : pathKeys(cwd);
  const trees = skippedTrees(project, cwd);
  // Both the written and the resolved form must be outside: a link in the project can point anywhere, and a link
  // elsewhere can point into the project.
  const outside = (keys: readonly string[]) => keys.every(key => !cwdKeys.includes(key) && !trees.some(tree => within(key, tree)));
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
    const allowed = absoluteEntry(entry) && outside(pathKeys(entry));
    for (const extension of extensions) {
      const candidate = join(entry, `git${extension}`);
      if (!regularFile(candidate)) continue;
      if (!allowed || !outside(pathKeys(candidate).map(dirname))) skipped = true;
      else if (executable(candidate)) return { program: candidate, skipped };
      else fallback ??= candidate;
    }
  }
  // A Git that only a skipped entry holds wins over one that cannot be executed, so the caller refuses the write.
  return { program: skipped ? undefined : fallback, skipped };
}

/**
 * The installed Git as an absolute path, or `undefined` when PATH has none.
 *
 * Git is never started by its bare name: Windows looks a bare name up in the working directory before PATH, so a
 * `git.exe` shipped in the project would run instead. Only absolute PATH entries are searched (on Windows with the
 * PATHEXT extensions a program can be started with directly, `.com` and `.exe`), and entries in `skippedTrees` or
 * naming the working directory are skipped, by their written and their resolved path. A regular file that is not
 * executable is returned only when no executable or skipped one exists, so starting it reports why it cannot run.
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
