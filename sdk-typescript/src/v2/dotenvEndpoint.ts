/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

import { badRequest } from './options.js'

/**
 * Bun loads a working-directory dotenv file into `process.env` before any
 * application code runs, as do `node --env-file` and dotenv preloads. An API
 * endpoint variable read from the environment can therefore come from a file
 * in whatever directory the program was started in. The 2.x clients take
 * their endpoint only from the environment, so when such a file sets the
 * variable that is present in the environment, the endpoint cannot be told
 * apart from one the user chose, and the client refuses to use it before any
 * request.
 *
 * Only the variable's presence in a file counts, never its value: runtimes
 * expand `$VAR` references in values while this reads raw text, so neither
 * equal nor different values prove where the environment's value came from.
 */

type FsModule = Pick<typeof import('node:fs'), 'existsSync' | 'readFileSync'>
type PathModule = Pick<typeof import('node:path'), 'resolve'>

/** The process inputs the scan reads (a test seam). @internal */
export interface DotenvScanInput {
  readonly env: Readonly<Record<string, string | undefined>>
  readonly argv: readonly string[]
  readonly execArgv: readonly string[]
  /** The directories a pre-loading runtime may have read a dotenv file from. */
  readonly dirs: readonly string[]
  /** Whether environment names ignore letter case (Windows). */
  readonly ignoreCase?: boolean
}

/**
 * The dotenv file names Bun and Next.js load on their own, plus the default
 * of `node --env-file` and of the dotenv preloader (`.env`).
 */
const PRELOADED_DOTENV_FILES = [
  '.env',
  '.env.local',
  '.env.development',
  '.env.development.local',
  '.env.production',
  '.env.production.local',
  '.env.test',
  '.env.test.local',
] as const

/** Node's or Bun's `process`, else `undefined` (browsers, workers, Deno). */
function nodeProcess(): NodeJS.Process | undefined {
  // Deno reads dotenv files only when told to, and reading the working
  // directory there may need a permission the program was not given.
  if ('Deno' in globalThis) return undefined
  const runtime: { readonly process?: NodeJS.Process } = globalThis
  const process = runtime.process
  if (process?.versions?.node === undefined && process?.versions?.bun === undefined) return undefined
  return process
}

function currentDir(process: NodeJS.Process | undefined): string | undefined {
  try {
    const dir = process?.cwd()
    return dir === '' ? undefined : dir
  } catch {
    return undefined
  }
}

/**
 * The working directory when this module loaded (when the SDK was first
 * imported). A runtime reads its dotenv files from the directory the process
 * started in, which an application may leave with `process.chdir()` before it
 * builds a client. No runtime exposes the directory it started in, so a
 * `chdir()` before the SDK is imported is covered only through `PWD` (see
 * `searchDirs`).
 */
const IMPORT_DIR = currentDir(nodeProcess())

/**
 * The directories searched: the current one, the one current when the SDK was
 * imported, and the shell's `PWD` when it is an absolute path. A shell sets
 * `PWD` to the directory it starts the program in, and `process.chdir()` does
 * not change it, so it also covers a `chdir()` before the import.
 */
export function searchDirs(current: string | undefined, importDir: string | undefined, pwd: string | undefined): string[] {
  const dirs: string[] = []
  for (const dir of [current, importDir, pwd]) {
    if (dir !== undefined && dir !== '' && !dirs.includes(dir)) dirs.push(dir)
  }
  return dirs
}

function absolutePwd(process: NodeJS.Process): string | undefined {
  const pwd = process.env.PWD
  if (pwd === undefined) return undefined
  try {
    return process.getBuiltinModule('node:path').isAbsolute(pwd) ? pwd : undefined
  } catch {
    return undefined
  }
}

/**
 * The dotenv paths the runtime or the dotenv preloader was told to read:
 * `--env-file` / `--env-file-if-exists` (Node and Bun), `DOTENV_CONFIG_PATH`
 * and a `dotenv_config_path=` argument (the dotenv preloader). Relative paths
 * are resolved against the search directories.
 */
export function explicitDotenvPaths(input: Pick<DotenvScanInput, 'env' | 'argv' | 'execArgv'>): string[] {
  const paths: string[] = []
  const { execArgv } = input
  for (let index = 0; index < execArgv.length; index++) {
    const arg = execArgv[index]
    if (!/^--env-file(?:-if-exists)?(?:=|$)/.test(arg)) continue
    const separator = arg.indexOf('=')
    if (separator !== -1) {
      const value = arg.slice(separator + 1)
      if (value !== '') paths.push(value)
      continue
    }
    const next = execArgv[index + 1]
    if (next !== undefined && next !== '' && !next.startsWith('-')) {
      paths.push(next)
      index++
    }
  }
  const configPath = input.env.DOTENV_CONFIG_PATH
  if (configPath !== undefined && configPath !== '') paths.push(configPath)
  for (const arg of input.argv) {
    if (!arg.startsWith('dotenv_config_path=')) continue
    const value = arg.slice('dotenv_config_path='.length)
    if (value !== '') paths.push(value)
  }
  return paths
}

/** The conventional names, plus Bun's `.env.<NODE_ENV>` files for another `NODE_ENV`. */
function conventionalNames(env: Readonly<Record<string, string | undefined>>): string[] {
  const names: string[] = [...PRELOADED_DOTENV_FILES]
  const mode = env.NODE_ENV
  if (mode !== undefined && /^[A-Za-z0-9_-]+$/.test(mode)) names.push(`.env.${mode}`, `.env.${mode}.local`)
  return names
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/**
 * Whether a dotenv file's text assigns `name`, on any line, in any of the
 * forms the loaders accept (`NAME=…`, `export NAME=…`, the dotenv package's
 * `NAME: …`). Letter case counts unless `ignoreCase` (Windows, whose
 * environment names ignore it). A line
 * inside a multi-line quoted value counts too: reporting such a file is
 * preferred to depending on how each loader reads quotes.
 */
export function dotenvAssigns(text: string, name: string, ignoreCase = false): boolean {
  const pattern = new RegExp(`^[ \\t]*(?:export[ \\t]+)?${escapeRegExp(name)}[ \\t]*(?:=|:)`, ignoreCase ? 'i' : '')
  return text
    .replace(/^\uFEFF/, '')
    .split(/\r\n|\r|\n/)
    .some((line) => pattern.test(line))
}

/**
 * The first dotenv file a pre-loading runtime may have read that assigns
 * `name`, or `undefined`. A file that cannot be read is skipped.
 */
export function dotenvFileAssigning(name: string, input: DotenvScanInput, fs: FsModule, path: PathModule): string | undefined {
  const candidates = new Set<string>()
  for (const file of [...explicitDotenvPaths(input), ...conventionalNames(input.env)]) {
    for (const dir of input.dirs) candidates.add(path.resolve(dir, file))
  }
  for (const file of candidates) {
    let text: string
    try {
      if (!fs.existsSync(file)) continue
      text = fs.readFileSync(file, 'utf8')
    } catch {
      continue
    }
    if (dotenvAssigns(text, name, input.ignoreCase === true)) return file
  }
  return undefined
}

function scanInput(process: NodeJS.Process): DotenvScanInput {
  const dirs = searchDirs(currentDir(process), IMPORT_DIR, absolutePwd(process))
  return {
    env: process.env,
    argv: process.argv,
    execArgv: process.execArgv,
    dirs,
    ignoreCase: process.platform === 'win32',
  }
}

/**
 * Throw `BadRequestError` when `name`, an endpoint variable present in the
 * process environment, is also assigned in a dotenv file that Node or Bun
 * (or a dotenv preload) may have loaded: one of the conventional names in a
 * directory `searchDirs` gives, or a path named by `--env-file` /
 * `DOTENV_CONFIG_PATH` / `dotenv_config_path=`. Other
 * runtimes, and a runtime without file access, are not checked.
 *
 * @internal
 */
export function refuseDotenvEndpoint(name: string): void {
  const process = nodeProcess()
  let file: string | undefined
  try {
    // Every Node release the SDK supports (>= 22.15) and current Bun have it;
    // a runtime that only imitates `process` may not: then no scan.
    if (process?.getBuiltinModule === undefined) return
    file = dotenvFileAssigning(name, scanInput(process), process.getBuiltinModule('node:fs'), process.getBuiltinModule('node:path'))
  } catch {
    // A scan that cannot run leaves the endpoint as the environment gives it.
    return
  }
  if (file === undefined) return
  throw badRequest(
    `${name} is set in the process environment, and \`${file}\`, a dotenv file the runtime may have loaded ` +
      `into it, also sets it, so the endpoint may not be one you chose; no request was sent. ` +
      `Remove ${name} from that file and set it in the environment of the process, or run the program from ` +
      `a directory whose dotenv files do not set it (with Bun, \`bun --no-env-file\` also stops it loading them).`,
  )
}
