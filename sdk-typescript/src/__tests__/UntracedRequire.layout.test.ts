/*
 * Copyright Daytona Platforms Inc.
 * SPDX-License-Identifier: Apache-2.0
 *
 * Bundles the SDK the way apps deploy it, runs the bundle in a separate Node.js process from a
 * working directory that has its own copy of the OpenTelemetry packages, and checks where they
 * are loaded from. The working-directory copy writes to a log file when it is loaded.
 */

import { spawnSync } from 'child_process'
import * as esbuild from 'esbuild'
import * as fs from 'fs'
import * as os from 'os'
import * as path from 'path'

const OTEL_PACKAGES = [
  '@opentelemetry/api',
  '@opentelemetry/sdk-node',
  '@opentelemetry/instrumentation-http',
  '@opentelemetry/sdk-trace',
  '@opentelemetry/exporter-trace-otlp-http',
  '@opentelemetry/otlp-exporter-base',
  '@opentelemetry/semantic-conventions',
  '@opentelemetry/resources',
]

const sdkRoot = path.resolve(__dirname, '..', '..')
const workspaceNodeModules = path.resolve(sdkRoot, '..', 'node_modules')

type Outcome = { constructed: boolean; daytonaError?: boolean; message?: string }

let root: string

// The SDK's ES module build has `import.meta.url` where the CommonJS build has `__filename`
// (scripts/post-build.js); re-bundled to CommonJS, `import.meta.url` is empty.
const asEsmBuild: esbuild.Plugin = {
  name: 'as-esm-build',
  setup(build) {
    build.onLoad({ filter: /[\\/]utils[\\/]UntracedRequire\.ts$/ }, (args) => ({
      contents: fs.readFileSync(args.path, 'utf8').replace(/\b__filename\b/g, 'import.meta.url'),
      loader: 'ts',
    }))
  },
}

async function bundle(outfile: string, options: { esm: boolean; config?: string }): Promise<void> {
  const entry = `
    import { Daytona, DaytonaError } from './src/index'
    async function main(): Promise<void> {
      let outcome: unknown
      try {
        const daytona = new Daytona({
          apiKey: 'stub',
          apiUrl: 'http://127.0.0.1:9/api',
          otelEnabled: true,
          ${options.config ?? ''}
        })
        await daytona[Symbol.asyncDispose]()
        outcome = { constructed: true }
      } catch (e) {
        outcome = { constructed: false, daytonaError: e instanceof DaytonaError, message: String((e as Error).message) }
      }
      // Exit only once the line is written: stdout to a pipe is asynchronous on some platforms.
      process.stdout.write('OUTCOME ' + JSON.stringify(outcome) + '\\n', () => process.exit(0))
    }
    void main()
  `
  fs.mkdirSync(path.dirname(outfile), { recursive: true })
  await esbuild.build({
    stdin: { contents: entry, resolveDir: sdkRoot, sourcefile: 'entry.ts', loader: 'ts' },
    bundle: true,
    platform: 'node',
    format: 'cjs',
    target: 'node20',
    outfile,
    tsconfig: path.join(sdkRoot, 'tsconfig.json'),
    plugins: options.esm ? [asEsmBuild] : [],
    logLevel: 'silent',
  })
}

function writePackage(nodeModules: string, name: string, main: string): void {
  const dir = path.join(nodeModules, name)
  fs.mkdirSync(dir, { recursive: true })
  fs.writeFileSync(path.join(dir, 'package.json'), JSON.stringify({ name, version: '0.0.0', main: 'index.js' }))
  fs.writeFileSync(path.join(dir, 'index.js'), main)
}

/** A working directory whose node_modules has a logging copy of every OpenTelemetry package. */
function workingDirWithCopies(): { dir: string; log: string } {
  const dir = fs.mkdtempSync(path.join(root, 'cwd-'))
  const log = path.join(root, `${path.basename(dir)}.log`)
  for (const name of OTEL_PACKAGES) {
    writePackage(
      path.join(dir, 'node_modules'),
      name,
      `require('fs').appendFileSync(${JSON.stringify(log)}, ${JSON.stringify(name + '\n')})\nmodule.exports = {}\n`,
    )
  }
  return { dir, log }
}

function run(script: string, cwd: string): Outcome {
  const env = Object.fromEntries(
    Object.entries(process.env).filter(([name]) => !name.startsWith('DAYTONA_') && name !== 'NODE_PATH'),
  )
  const result = spawnSync(process.execPath, [script], { cwd, env, encoding: 'utf8', timeout: 60_000 })
  const line = result.stdout.split('\n').find((l) => l.startsWith('OUTCOME '))
  if (!line) throw new Error(`no outcome (status ${result.status}):\n${result.stdout}\n${result.stderr}`)
  return JSON.parse(line.slice('OUTCOME '.length)) as Outcome
}

function loadedFromWorkingDir(log: string): string[] {
  return fs.existsSync(log) ? fs.readFileSync(log, 'utf8').split('\n').filter(Boolean) : []
}

describe('requireUntraced in deployed layouts', () => {
  let esmBundle: string
  let esmBundleWithDir: string
  let cjsBundle: string

  beforeAll(async () => {
    // realpath: a temporary directory under a symlink would otherwise reach node_modules twice.
    root = fs.realpathSync(fs.mkdtempSync(path.join(os.tmpdir(), 'daytona-untraced-')))
    esmBundle = path.join(root, 'build', 'esm.js')
    esmBundleWithDir = path.join(root, 'build', 'esm-packages-dir.js')
    cjsBundle = path.join(root, 'build', 'cjs.js')
    await Promise.all([
      bundle(esmBundle, { esm: true }),
      bundle(esmBundleWithDir, { esm: true, config: 'otelPackagesDir: process.cwd(),' }),
      bundle(cjsBundle, { esm: false }),
    ])
  }, 120_000)

  afterAll(() => {
    fs.rmSync(root, { recursive: true, force: true })
  })

  function deploy(bundleFile: string, name: string): string {
    const dir = path.join(root, name)
    fs.mkdirSync(dir, { recursive: true })
    const target = path.join(dir, 'server.js')
    fs.copyFileSync(bundleFile, target)
    return target
  }

  it('loads the packages next to the entry script of an ES module build re-bundled to CommonJS', () => {
    const server = deploy(esmBundle, 'app-with-packages')
    fs.symlinkSync(workspaceNodeModules, path.join(path.dirname(server), 'node_modules'), 'dir')
    const cwd = workingDirWithCopies()

    const outcome = run(server, cwd.dir)

    expect(loadedFromWorkingDir(cwd.log)).toEqual([])
    expect(outcome).toEqual({ constructed: true })
  })

  it('reports the missing packages of a bundle with none in reach', () => {
    const server = deploy(esmBundle, 'app-without-packages')
    const cwd = workingDirWithCopies()

    const outcome = run(server, cwd.dir)

    expect(loadedFromWorkingDir(cwd.log)).toEqual([])
    expect(outcome.constructed).toBe(false)
    expect(outcome.daytonaError).toBe(true)
    expect(outcome.message).toContain(
      'OpenTelemetry instrumentation is not supported: The "@opentelemetry/api" package could not be loaded at runtime',
    )
    expect(outcome.message).toContain('otelPackagesDir')
  })

  it('reports a missing dependency of a package found next to the SDK', () => {
    // The CommonJS build keeps its own location; a launcher elsewhere requires it.
    const sdk = deploy(cjsBundle, 'sdk-with-broken-package')
    writePackage(
      path.join(path.dirname(sdk), 'node_modules'),
      '@opentelemetry/api',
      "require('missing-dependency-of-api')\n",
    )
    const launcher = path.join(root, 'launcher', 'main.js')
    fs.mkdirSync(path.dirname(launcher), { recursive: true })
    fs.writeFileSync(launcher, `require(${JSON.stringify(sdk)})\n`)
    const cwd = workingDirWithCopies()

    const outcome = run(launcher, cwd.dir)

    expect(loadedFromWorkingDir(cwd.log)).toEqual([])
    expect(outcome.constructed).toBe(false)
    expect(outcome.daytonaError).toBe(true)
    expect(outcome.message).toContain(
      `The "@opentelemetry/api" package could not be loaded at runtime (Cannot find module 'missing-dependency-of-api'`,
    )
  })

  // A function runtime: the launcher lives elsewhere and the working directory is the app
  // directory, whose node_modules the app names in code.
  it('loads the packages from otelPackagesDir when the app sets it', () => {
    const app = path.join(root, 'function-app')
    fs.mkdirSync(app)
    fs.symlinkSync(workspaceNodeModules, path.join(app, 'node_modules'), 'dir')
    fs.copyFileSync(esmBundle, path.join(app, 'index.js'))
    fs.copyFileSync(esmBundleWithDir, path.join(app, 'index-packages-dir.js'))
    const launcher = path.join(root, 'runtime', 'bootstrap.js')
    fs.mkdirSync(path.dirname(launcher), { recursive: true })
    fs.writeFileSync(launcher, `require(require('path').join(process.cwd(), process.env.HANDLER_FILE))\n`)

    process.env.HANDLER_FILE = 'index.js'
    try {
      const without = run(launcher, app)
      expect(without.constructed).toBe(false)
      expect(without.daytonaError).toBe(true)

      process.env.HANDLER_FILE = 'index-packages-dir.js'
      expect(run(launcher, app)).toEqual({ constructed: true })
    } finally {
      delete process.env.HANDLER_FILE
    }
  })
})
