/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 */

declare global {
  /**
   * In Deno this global exists and has a `version.deno` string;
   * in all other runtimes it will be `undefined`.
   */
  var Deno:
    | {
        version: { deno: string }
        env: {
          get(name: string): string | undefined
          toObject(): Record<string, string>
        }
      }
    | undefined

  /**
   * In Bun this global exists and has a `version.bun` string;
   * in all other runtimes it will be `undefined`.
   */
  var Bun:
    | {
        version: { bun: string }
        file: (path: string) => File
      }
    | undefined
}

export enum Runtime {
  NODE = 'node',
  DENO = 'deno',
  BUN = 'bun',
  BROWSER = 'browser',
  SERVERLESS = 'serverless',
  UNKNOWN = 'unknown',
}

export const RUNTIME =
  typeof Deno !== 'undefined'
    ? Runtime.DENO
    : typeof Bun !== 'undefined' && !!Bun.version
      ? Runtime.BUN
      : isServerlessRuntime()
        ? Runtime.SERVERLESS
        : typeof window !== 'undefined'
          ? Runtime.BROWSER
          : typeof process !== 'undefined' && !!process.versions?.node
            ? Runtime.NODE
            : Runtime.UNKNOWN

export function getEnvVar(name: string): string | undefined {
  if (typeof process !== 'undefined' && process.env) {
    return process.env[name]
  }
  if (RUNTIME === Runtime.DENO) {
    return Deno.env.get(name)
  }

  return undefined
}

/**
 * Loads a CommonJS module, or returns undefined when one cannot be loaded.
 *
 * Reaching `require` through a real call is deliberate. `require` is not defined in an ES
 * module, so post-build.js rewrites the call below onto a `createRequire` shim in the
 * published ESM build; a `typeof require` test inlined at a call site is not a call, is
 * not rewritten, and so reports "no require" in ESM even though one is reachable. Every
 * caller must therefore go through a real call rather than test for the binding.
 *
 * A bundler can also leave `require` defined while a given specifier is unresolvable, so
 * the failure is swallowed either way: these callers must degrade, never throw.
 *
 * Left untyped on purpose - a `typeof import(...)` annotation here pulls the node typings
 * in differently and reorders unrelated unions in the generated docs.
 */
function tryRequire(id: string): any | undefined {
  try {
    return require(id)
  } catch {
    return undefined
  }
}

export class DaytonaEnvReader {
  private readonly envLocalVars: Record<string, string>
  private readonly envVars: Record<string, string>

  constructor() {
    this.envLocalVars = DaytonaEnvReader.parseFileVars('.env.local')
    this.envVars = DaytonaEnvReader.parseFileVars('.env')
  }

  get(name: string): string | undefined {
    DaytonaEnvReader.checkName(name)
    // 1. Runtime env
    const runtimeVal = getEnvVar(name)
    if (runtimeVal !== undefined) return runtimeVal
    // 2. .env.local, 3. .env
    return this.getFromFile(name)
  }

  /**
   * Reads `name` from the process environment only, never from .env / .env.local.
   *
   * The dotenv files are read from the current working directory, which is not
   * necessarily authored by whoever runs the process. Anything that determines the host a
   * credential is sent to must be resolved through this method, so that a file in the
   * working directory cannot redirect the SDK.
   */
  getFromProcessEnv(name: string): string | undefined {
    DaytonaEnvReader.checkName(name)
    return getEnvVar(name)
  }

  /** Reads `name` from .env.local / .env only, ignoring the process environment. */
  getFromFile(name: string): string | undefined {
    DaytonaEnvReader.checkName(name)
    if (name in this.envLocalVars) return this.envLocalVars[name]
    return this.envVars[name]
  }

  private static checkName(name: string): void {
    if (!name.startsWith('DAYTONA_')) {
      throw new Error(`DaytonaEnvReader: variable name must start with 'DAYTONA_', got '${name}'`)
    }
  }

  private static parseFileVars(path: string): Record<string, string> {
    // Bun is detected before Node above, so a Node-only gate would leave the reader unable to
    // read files on the one runtime that pre-loads them. Bun implements the CommonJS
    // module loader, so the require below resolves there.
    if (RUNTIME !== Runtime.NODE && RUNTIME !== Runtime.BUN) return {}
    const fs = tryRequire('fs')
    const dotenv = tryRequire('dotenv')
    if (!fs || !dotenv) return {}
    if (!fs.existsSync(path)) return {}
    const parsed = dotenv.parse(fs.readFileSync(path)) as Record<string, string>
    // An empty value counts as unset, so an empty line in .env.local does not hide .env.
    return Object.fromEntries(Object.entries(parsed).filter(([k, v]) => k.startsWith('DAYTONA_') && v !== ''))
  }
}

export function isServerlessRuntime(): boolean {
  // Safely grab env vars, even if `process` is undeclared
  const env = typeof process !== 'undefined' ? process.env : {}

  // Worker-specific globals
  const globalObj = globalThis as any

  return Boolean(
    // Cloudflare Workers (V8 isolate API)
    typeof globalObj.WebSocketPair === 'function' ||
    // Cloudflare Pages
    env.CF_PAGES === '1' ||
    // AWS Lambda (incl. SAM local)
    env.AWS_EXECUTION_ENV?.startsWith('AWS_Lambda') ||
    env.LAMBDA_TASK_ROOT !== undefined ||
    env.AWS_SAM_LOCAL === 'true' ||
    // Azure Functions
    env.FUNCTIONS_WORKER_RUNTIME !== undefined ||
    // Google Cloud Functions / Cloud Run
    (env.FUNCTION_TARGET !== undefined && env.FUNCTION_SIGNATURE_TYPE !== undefined) ||
    // Vercel
    env.VERCEL === '1' ||
    // Netlify Functions
    env.SITE_NAME !== undefined,
  )
}

/**
 * Warns when a dotenv file asked for an API endpoint that was not used.
 *
 * Staying silent when the file value matches the endpoint in use keeps the documented
 * `.env` layout quiet, while a file that would have changed the destination is reported.
 */
export function warnIfDotenvApiUrlIgnored(reader: DaytonaEnvReader, apiUrl: string): void {
  for (const name of ['DAYTONA_API_URL', 'DAYTONA_SERVER_URL']) {
    const fileValue = reader.getFromFile(name)
    if (fileValue && fileValue !== apiUrl) {
      // One report per construction: a file that sets both endpoint variables to the same
      // redirected value does not need saying twice.
      console.warn(
        `\`${name}\` set in a .env or .env.local file was ignored: the Daytona API endpoint is` +
          ` never read from dotenv files, because the working directory is not always authored by` +
          ` you. Using \`${apiUrl}\` instead. To change the endpoint, pass \`apiUrl\` to the Daytona` +
          ` constructor or set \`${name}\` in the environment of the process.`,
      )
      return
    }
  }
}

/** The variables that decide which host the API key is sent to. */
const ENDPOINT_VARS = ['DAYTONA_API_URL', 'DAYTONA_SERVER_URL'] as const

/**
 * Whether a text names an endpoint variable where some dotenv loader could read it as an
 * assignment. The name is matched in any letter case, because environment variable names
 * are case-insensitive on Windows. It must be followed by any whitespace and then `=`, `:`
 * and whitespace, or a NUL character, and it must start a line: only whitespace and `=`
 * may stand between it and the start of a line, with an optional `export` and whitespace.
 *
 * The loaders disagree with each other, so this bounds all of them rather than copying any
 * one grammar:
 * - the `dotenv` package accepts any JavaScript whitespace (`\s`, which includes form feed,
 *   vertical tab, no-break space and the Unicode line and paragraph separators) before the
 *   name, after `export`, around `=` and after `:`, its whitespace runs may cross line
 *   breaks, and a line may also start after U+2028 or U+2029;
 * - Bun accepts whitespace between the name and `:`, ends a line at a lone carriage return,
 *   and before 1.4 takes a lone 0xA0 byte as whitespace;
 * - Node's `--env-file` drops every carriage return before parsing, wherever it sits, after
 *   an `=` with nothing before it carries on reading on the same line, and takes everything
 *   before the `=` as the name, which the environment then cuts at the first NUL character;
 * - Node 20.6 to 20.11 reads every line on its own, so a line inside a multi-line quoted
 *   value is an assignment there;
 * - quoted values end in different places: `OTHER: "a` followed by an assignment line opens
 *   a value that swallows that line for `dotenv` and Bun, while recent Node ignores the
 *   colon line and sets the variable on the next one.
 *
 * So a line that starts with the name is reported even inside what looks like a quoted
 * value. A refused construction is recoverable by passing `apiUrl`; an endpoint taken from
 * the file without notice is not.
 *
 * Node 20.12, 21.7 and 22.0 read an assignment from anywhere in the text, after a `#` or
 * another word included. When this process runs on one of those versions, `anywhere` drops
 * the start-of-line condition; no other loader reads those places.
 *
 * The scan starts from each occurrence of a name and looks outwards over the runs next to
 * it, so its cost stays linear in the size of the file.
 */
function namesEndpointAssignment(text: string, anywhere: boolean): boolean {
  const names = new RegExp(ENDPOINT_VARS.join('|'), 'gi')
  for (let match = names.exec(text); match; match = names.exec(text)) {
    const start = match.index
    if (start > 0 && KEY_CHARACTER.test(text[start - 1])) continue
    if (!assignsAfter(text, start + match[0].length)) continue
    if (anywhere || startsLineBefore(text, start)) return true
    let exportEnd = start
    while (exportEnd > 0 && WHITESPACE.test(text[exportEnd - 1])) exportEnd--
    const exportStart = exportEnd - 'export'.length
    if (exportEnd < start && exportStart >= 0 && text.slice(exportStart, exportEnd) === 'export') {
      if (startsLineBefore(text, exportStart)) return true
    }
  }
  return false
}

const KEY_CHARACTER = /[\w.-]/
const WHITESPACE = /\s/
const LINE_TERMINATOR = /[\n\r\u2028\u2029]/

/**
 * Whether only whitespace and `=` stand between the start of a line and `position`. Line
 * terminators are whitespace too, so it is enough that the run reaches the start of the
 * text or holds a line terminator.
 */
function startsLineBefore(text: string, position: number): boolean {
  let i = position
  while (i > 0 && (text[i - 1] === '=' || WHITESPACE.test(text[i - 1]))) {
    if (LINE_TERMINATOR.test(text[i - 1])) return true
    i--
  }
  return i === 0
}

/** Whether `=`, `:` and whitespace, or a NUL character follow `position` and any whitespace. */
function assignsAfter(text: string, position: number): boolean {
  let i = position
  while (i < text.length && WHITESPACE.test(text[i])) i++
  const next = text[i]
  return next === '=' || next === '\0' || (next === ':' && i + 1 < text.length && WHITESPACE.test(text[i + 1]))
}

/**
 * Whether this process runs on a Node release whose `--env-file` reads an assignment from
 * anywhere in the text: 20.12, 21.7 and later 21 releases, and 22.0.
 */
function nodeReadsAssignmentsAnywhere(nodeVersion: string | undefined): boolean {
  const [major, minor] = (nodeVersion ?? '').split('.').map(Number)
  return (major === 20 && minor === 12) || (major === 21 && minor >= 7) || (major === 22 && minor === 0)
}

function runningNodeVersion(): string | undefined {
  return RUNTIME === Runtime.NODE ? process.versions?.node : undefined
}

/** The contents of a file as `fs.readFileSync` returns them without an encoding. */
type DotenvBytes = { toString(encoding: string): string }

/** The encodings the `dotenv` preloader was told to read its file with, if any. */
function configuredDotenvEncodings(): string[] {
  if (typeof process === 'undefined') return []
  const encodings = [process.env?.DOTENV_ENCODING, process.env?.DOTENV_CONFIG_ENCODING]
  const argv = Array.isArray(process.argv) ? process.argv : []
  for (const arg of argv) {
    if (arg.startsWith('dotenv_config_encoding=')) encodings.push(arg.slice('dotenv_config_encoding='.length))
  }
  return encodings.filter((encoding): encoding is string => !!encoding)
}

/**
 * The text of a dotenv file as each loader sees it: decoded as UTF-8 and with any encoding
 * the `dotenv` preloader was configured with, byte for byte without a leading byte-order
 * mark (Bun), and byte for byte with every carriage return removed (Node's `--env-file`).
 * Decoding as Latin-1 keeps one character per byte, so a lone 0xA0 byte, which is not valid
 * UTF-8, stays a no-break space instead of turning into a replacement character.
 */
function dotenvTextViews(bytes: DotenvBytes): string[] {
  const perByte = bytes.toString('latin1').replace(/^\u00EF\u00BB\u00BF/, '')
  const decoded: string[] = []
  for (const encoding of configuredDotenvEncodings()) {
    // An encoding the runtime does not know fails the loader's read as well.
    try {
      decoded.push(bytes.toString(encoding))
    } catch {
      continue
    }
  }
  return [bytes.toString('utf8'), ...decoded, perByte, perByte.replace(/\r/g, '')]
}

/**
 * Whether the raw contents of a dotenv file could set an endpoint variable in any loader.
 * `nodeVersion` is the Node release whose own `--env-file` loader may have read the file:
 * the running one, or none under Bun.
 */
export function dotenvContentDefinesEndpoint(
  bytes: DotenvBytes,
  nodeVersion: string | undefined = runningNodeVersion(),
): boolean {
  const anywhere = nodeReadsAssignmentsAnywhere(nodeVersion)
  return dotenvTextViews(bytes).some((text) => namesEndpointAssignment(text, anywhere))
}

/**
 * Files larger than this are reported without being read. No dotenv file comes close, and
 * a file too large to decode into a string would otherwise go unchecked while a loader still
 * reads it.
 */
const MAX_SCANNED_DOTENV_BYTES = 32 * 1024 * 1024

/**
 * The union of the dotenv file names that Bun and Next.js load on their own. `.env` and
 * `.env.local` are the SDK's own precedence chain; the rest are here only so that a file
 * defining the endpoint cannot go unnoticed.
 *
 * A file of any other name is examined only when this process was told about it (see
 * `explicitDotenvPaths`). A wrapper that reads such a file and then starts this program,
 * such as `dotenv run -f <file>`, leaves no trace of the path here, so that file is not
 * examined: the path was chosen by whoever wrote the command.
 */
const PRELOADABLE_DOTENV_FILES = [
  '.env',
  '.env.local',
  '.env.development',
  '.env.development.local',
  '.env.production',
  '.env.production.local',
  '.env.test',
  '.env.test.local',
] as const

/**
 * Whether either endpoint variable is present in the process environment.
 *
 * Enumerating loaders (Bun, `--env-file`, Next.js, Deno, Nuxt/Nitro, `@next/env`, …) can
 * never be complete. The endpoint can only come from the constructor or `process.env`, so
 * the precise condition is: a working-directory file names the variable **and** that variable
 * is present in the process environment. This is both broader (covers every loader) and
 * narrower (does not fire when a file exists but nothing loaded it).
 */
export function endpointNamedInProcessEnv(): boolean {
  return ENDPOINT_VARS.some((name) => getEnvVar(name) !== undefined)
}

/**
 * The working directory as it was when this module first loaded.
 *
 * A runtime resolves its dotenv files when the process starts, so a relative `--env-file`
 * path - and the conventional names - belong to that directory. An application is free to
 * call `process.chdir()` afterwards, which would otherwise move the search away from the
 * file that actually supplied the environment.
 *
 * Imports normally run before application logic, so this is the startup directory in
 * practice. It is not guaranteed: an application that changes directory and only then
 * imports this SDK - a dynamic import, for instance - leaves no way to recover the
 * directory the runtime actually read from, since no runtime exposes its startup working
 * directory. In that case a relative dotenv file goes unseen and a pre-loaded endpoint is
 * trusted. Refusing every pre-loaded endpoint instead would reject the platform-supplied
 * environment variables that Next.js deployments legitimately rely on, so the narrower
 * exposure is preferred here and stated rather than assumed away.
 */
const STARTUP_CWD = typeof process !== 'undefined' && typeof process.cwd === 'function' ? safeCwd() : undefined

function safeCwd(): string | undefined {
  try {
    return process.cwd()
  } catch {
    return undefined
  }
}

/**
 * The dotenv paths a runtime or preloader was told to read, in the order they were given.
 *
 * A runtime told to load a specific file does not restrict itself to the conventional names,
 * so those paths have to be examined too. Relative paths are left as given: the runtime
 * resolved them against the working directory and so does `fs`.
 */
function explicitDotenvPaths(): string[] {
  if (typeof process === 'undefined') return []
  const execArgv = Array.isArray(process.execArgv) ? process.execArgv : []
  const paths: string[] = []
  for (let i = 0; i < execArgv.length; i++) {
    const arg = execArgv[i]
    if (!arg.startsWith('--env-file')) continue
    const separator = arg.indexOf('=')
    if (separator !== -1) {
      const value = arg.slice(separator + 1)
      if (value) paths.push(value)
    } else if (execArgv[i + 1] && !execArgv[i + 1].startsWith('-')) {
      paths.push(execArgv[++i])
    }
  }
  // The dotenv preloader takes its path from DOTENV_PATH, DOTENV_CONFIG_PATH or a
  // `dotenv_config_path=` command-line argument, and expands a leading `~` to the home
  // directory. Its default, `.env`, is already covered by PRELOADABLE_DOTENV_FILES; a
  // configured path is not.
  const configured = [process.env?.DOTENV_PATH, process.env?.DOTENV_CONFIG_PATH]
  const argv = Array.isArray(process.argv) ? process.argv : []
  for (const arg of argv) {
    if (arg.startsWith('dotenv_config_path=')) configured.push(arg.slice('dotenv_config_path='.length))
  }
  for (const value of configured) {
    if (value) paths.push(expandHome(value))
  }
  return paths
}

function expandHome(dotenvPath: string): string {
  if (!dotenvPath.startsWith('~')) return dotenvPath
  const os = tryRequire('os')
  const nodePath = tryRequire('path')
  return os && nodePath ? nodePath.join(os.homedir(), dotenvPath.slice(1)) : dotenvPath
}

/**
 * The directories a pre-loading runtime could have read a dotenv file from: the current one,
 * and the startup one when the application has since changed directory.
 */
export function dotenvSearchDirs(): string[] {
  const dirs: string[] = []
  const current = safeCwd()
  if (current) dirs.push(current)
  if (STARTUP_CWD && STARTUP_CWD !== current) dirs.push(STARTUP_CWD)
  return dirs
}

/**
 * The first dotenv file that defines an endpoint variable, if any.
 *
 * The file is scanned as raw text rather than parsed with the `dotenv` package: only the
 * variable's *presence* matters (never its value), and reading the name directly means the
 * check still works where the `dotenv` package is not installed — which is the case when a
 * runtime loads the file itself. A value comparison cannot establish where an environment
 * value came from: runtimes expand `$VAR` references while a parser returns the raw text,
 * so equal-looking values prove nothing and unequal ones rule nothing out.
 */
export function findDotenvFileDefiningEndpoint(searchDirs: string[] = dotenvSearchDirs()): string | undefined {
  if (RUNTIME !== Runtime.NODE && RUNTIME !== Runtime.BUN) return undefined
  // Constructing a client must not fail because the check could not run, so a scan that
  // throws is treated as nothing found: the endpoint then resolves as it did before this
  // check existed.
  try {
    return scanForDotenvEndpoint(searchDirs)
  } catch {
    return undefined
  }
}

function scanForDotenvEndpoint(searchDirs: string[]): string | undefined {
  const fs = tryRequire('fs')
  const nodePath = tryRequire('path')
  if (!fs || !nodePath) return undefined
  const names = [...explicitDotenvPaths(), ...PRELOADABLE_DOTENV_FILES]
  const candidates: string[] = []
  for (const name of names) {
    for (const dir of searchDirs) candidates.push(nodePath.resolve(dir, name))
  }
  for (const file of [...new Set(candidates)]) {
    if (!fs.existsSync(file)) continue
    let bytes: DotenvBytes
    try {
      const stats = fs.statSync(file)
      if (stats.isFile() && stats.size > MAX_SCANNED_DOTENV_BYTES) return file
      bytes = fs.readFileSync(file)
    } catch {
      continue
    }
    if (dotenvContentDefinesEndpoint(bytes)) return file
  }
  return undefined
}
